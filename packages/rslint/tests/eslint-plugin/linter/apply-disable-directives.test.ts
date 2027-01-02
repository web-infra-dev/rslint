import { describe, test, expect } from 'rstack/test';
import { makeFixer } from '../../../src/eslint-plugin/linter/fixer.js';
import { applyDisableDirectives } from '../../../src/eslint-plugin/linter/apply-disable-directives.js';
import {
  buildDiagnostic,
  getDiagnosticStartLoc,
  type Diagnostic,
} from '../../../src/eslint-plugin/linter/diagnostic-builder.js';
import {
  parseDirectiveRuleIds,
  type EngineDisableDirective,
} from '../../../src/eslint-plugin/source-code/directive-comments.js';
import {
  buildLineStartOffsets,
  offsetToLineColumn,
  type LocPosition,
} from '../../../src/languages/js/positions.js';

function referenceApplyDisableDirectives(opts: {
  directives: readonly EngineDisableDirective[];
  diagnostics: readonly Diagnostic[];
  lineStartOffsets: readonly number[];
}): Diagnostic[] {
  if (opts.diagnostics.length === 0) return [];
  if (opts.directives.length === 0) return opts.diagnostics.slice();

  interface RefBlock {
    type: 'disable' | 'enable';
    line: number;
    column: number;
    ruleId: string | null;
  }
  const blockDirectives: RefBlock[] = [];
  const lineDisabled = new Map<number, Set<string> | null>();

  for (const d of opts.directives) {
    const ruleIds = parseDirectiveRuleIds(d.value);
    if (d.type === 'disable' || d.type === 'enable') {
      if (ruleIds === null) {
        blockDirectives.push({
          type: d.type,
          line: d.startLine,
          column: d.startColumn,
          ruleId: null,
        });
      } else {
        for (const r of ruleIds) {
          blockDirectives.push({
            type: d.type,
            line: d.startLine,
            column: d.startColumn,
            ruleId: r,
          });
        }
      }
    } else {
      const targetLine =
        d.type === 'disable-line' ? d.startLine : d.endLine + 1;
      if (ruleIds === null) {
        lineDisabled.set(targetLine, null);
      } else {
        const existing = lineDisabled.get(targetLine);
        if (existing !== null) {
          if (existing === undefined) {
            lineDisabled.set(targetLine, new Set(ruleIds));
          } else {
            for (const r of ruleIds) existing.add(r);
          }
        }
      }
    }
  }
  blockDirectives.sort((a, b) => a.line - b.line || a.column - b.column);

  if (blockDirectives.length === 0 && lineDisabled.size === 0) {
    return opts.diagnostics.slice();
  }

  const refIsLineDisabled = (loc: LocPosition, ruleName: string): boolean => {
    let targetLine: number;
    if (loc.column >= 0) {
      targetLine = loc.line;
    } else if (!(loc.column >= -1)) {
      targetLine = loc.line - 1;
    } else {
      return false;
    }
    const entry = lineDisabled.get(targetLine);
    if (entry === undefined) return false;
    return entry === null || entry.has(ruleName);
  };

  const refIsBlockDisabled = (loc: LocPosition, ruleName: string): boolean => {
    let active = 0;
    for (let i = 0; i < blockDirectives.length; i++) {
      const dir = blockDirectives[i];
      if (!(
        dir.line < loc.line ||
        (dir.line === loc.line && dir.column <= loc.column)
      )) {
        break;
      }
      if (dir.ruleId === null || dir.ruleId === ruleName) {
        if (dir.type === 'disable') {
          active++;
        } else {
          active = 0;
        }
      }
    }
    return active > 0;
  };

  const out: Diagnostic[] = [];
  for (const d of opts.diagnostics) {
    const loc =
      getDiagnosticStartLoc(d) ??
      (opts.lineStartOffsets.length === 0
        ? { line: 1, column: d.startPos }
        : offsetToLineColumn(d.startPos, opts.lineStartOffsets));
    if (lineDisabled.size > 0 && refIsLineDisabled(loc, d.ruleName)) {
      continue;
    }
    if (blockDirectives.length > 0 && refIsBlockDisabled(loc, d.ruleName)) {
      continue;
    }
    out.push(d);
  }
  return out;
}

describe('applyDisableDirectives rule-bucketed binary search differential parity', () => {
  test('wildcard disable followed by specific enable (and vice versa) matches ESLint state machine', () => {
    const lso = [0, 20, 40, 60, 80, 100];
    const directives: EngineDisableDirective[] = [
      {
        type: 'disable',
        value: '',
        startLine: 1,
        startColumn: 0,
        endLine: 1,
      },
      {
        type: 'enable',
        value: 'no-console',
        startLine: 2,
        startColumn: 0,
        endLine: 2,
      },
      {
        type: 'disable',
        value: 'no-console, no-alert',
        startLine: 4,
        startColumn: 5,
        endLine: 4,
      },
      {
        type: 'enable',
        value: '',
        startLine: 5,
        startColumn: 0,
        endLine: 5,
      },
      {
        type: 'disable',
        value: 'no-debugger',
        startLine: 6,
        startColumn: 0,
        endLine: 6,
      },
    ];
    const diagnostics: Diagnostic[] = [
      // Line 3: no-console re-enabled by specific enable, no-alert still suppressed by wildcard!
      { ruleName: 'no-console', message: 'c3', startPos: 42, endPos: 45 },
      { ruleName: 'no-alert', message: 'a3', startPos: 42, endPos: 45 },
      // Line 4 col 4 (before col 5 disable): no-console still enabled!
      { ruleName: 'no-console', message: 'c4-pre', startPos: 64, endPos: 65 },
      // Line 4 col 5 (exact boundary): no-console disabled again!
      { ruleName: 'no-console', message: 'c4-at', startPos: 65, endPos: 66 },
      // Line 5 col 2 (after wildcard enable): both no-console and no-alert re-enabled!
      { ruleName: 'no-console', message: 'c5', startPos: 82, endPos: 84 },
      { ruleName: 'no-alert', message: 'a5', startPos: 82, endPos: 84 },
    ];

    const actual = applyDisableDirectives({
      directives,
      diagnostics,
      lineStartOffsets: lso,
    });
    const expected = referenceApplyDisableDirectives({
      directives,
      diagnostics,
      lineStartOffsets: lso,
    });
    expect(actual).toEqual(expected);
    expect(actual.map((d) => d.message)).toEqual(['c3', 'c4-pre', 'c5', 'a5']);
  });

  test('the last matching event wins when wildcard and specific directives share a position', () => {
    const at = { startLine: 1, startColumn: 0, endLine: 1 };
    const wildcard: EngineDisableDirective = {
      ...at,
      type: 'disable',
      value: '',
    };
    const enable: EngineDisableDirective = {
      ...at,
      type: 'enable',
      value: 'no-console',
    };
    const diagnostics: Diagnostic[] = [
      { ruleName: 'no-console', message: 'c', startPos: 0, endPos: 1 },
      { ruleName: 'no-alert', message: 'a', startPos: 0, endPos: 1 },
    ];
    const apply = (directives: EngineDisableDirective[]) =>
      applyDisableDirectives({
        directives,
        diagnostics,
        lineStartOffsets: [0],
      });
    expect(apply([wildcard, enable])).toEqual([diagnostics[0]]);
    expect(apply([enable, wildcard])).toEqual([]);
  });

  test('2,000 randomized directive + diagnostic streams have 0 differences vs linear oracle', () => {
    let seed = 0x9e3779b9;
    const nextRand = (): number => {
      seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
      return seed >>> 8;
    };
    const pick = <T>(arr: readonly T[]): T => arr[nextRand() % arr.length];

    const rules = [
      'plugin/r0',
      'plugin/r1',
      'plugin/r2',
      'plugin/r3',
      'plugin/r4',
      'plugin/r5',
      'other/unmentioned',
    ] as const;
    const dirKinds = [
      'disable',
      'enable',
      'disable',
      'enable',
      'disable-line',
      'disable-next-line',
    ] as const;
    const specialCols = [-2, -1.5, -1, -0.5, 0, 1, 5, 12, 999];
    const fixer = makeFixer();
    const dummyText = Array.from(
      { length: 30 },
      (_, i) => `const line_${i} = ${i};`,
    ).join('\n');
    const lso = buildLineStartOffsets(dummyText);

    for (let caseIdx = 0; caseIdx < 2000; caseIdx++) {
      // Include small files and larger mixed directive streams.
      const dirCount =
        caseIdx < 200 ? caseIdx % 7 : (nextRand() % 42) + (caseIdx % 5);
      const diagCount =
        caseIdx < 200 ? (caseIdx * 3) % 6 : (nextRand() % 45) + 1;

      const directives: EngineDisableDirective[] = [];
      for (let i = 0; i < dirCount; i++) {
        const type = pick(dirKinds);
        // Cluster lines/columns tightly on odd cases to force same-(line, col) ties.
        const maxLines = caseIdx % 2 === 0 ? 28 : 6;
        const startLine = (nextRand() % maxLines) + 1;
        const startColumn =
          caseIdx % 2 === 0 ? nextRand() % 20 : (nextRand() % 3) * 4;
        const endLine =
          type === 'disable-next-line' && nextRand() % 5 === 0
            ? startLine + (nextRand() % 3)
            : startLine;

        const mode = nextRand() % 5;
        let value: string;
        if (mode === 0) {
          value = nextRand() % 2 === 0 ? '' : '   ';
        } else if (mode === 1) {
          value = pick(rules);
        } else if (mode === 2) {
          value = `${pick(rules)}, ${pick(rules)}`;
        } else if (mode === 3) {
          value = `${pick(rules)}, ${pick(rules)}, ${pick(rules)} -- reason`;
        } else {
          value = '-- justification-only wildcard';
        }

        directives.push({
          type,
          value,
          startLine,
          startColumn,
          endLine,
        });
      }

      const diagnostics: Diagnostic[] = [];
      for (let j = 0; j < diagCount; j++) {
        const ruleName = pick(rules);
        const locKind = nextRand() % 5;
        if (locKind === 0) {
          // Raw offset diagnostic
          const pos = nextRand() % (dummyText.length + 1);
          diagnostics.push({
            ruleName,
            message: `m${j}`,
            startPos: pos,
            endPos: pos,
          });
        } else if (locKind === 1) {
          // Special column (including -1, -2, -0.5, 999)
          const line = (nextRand() % 32) - 1; // includes 0 and past-EOF
          const col = pick(specialCols);
          const built = buildDiagnostic({
            ruleName,
            descriptor: { loc: { line, column: col }, message: `m${j}` },
            text: dummyText,
            messages: {},
            fixer,
            collectFixes: false,
            suggestionsMode: 'off',
            lsoCache: lso,
          });
          if (built) diagnostics.push(built);
        } else if (locKind === 2) {
          // Omitted column -> declaredStartLoc.column === NaN
          const line = (nextRand() % 30) + 1;
          const built = buildDiagnostic({
            ruleName,
            descriptor: { loc: { line } as never, message: `m${j}` },
            text: dummyText,
            messages: {},
            fixer,
            collectFixes: false,
            suggestionsMode: 'off',
            lsoCache: lso,
          });
          if (built) diagnostics.push(built);
        } else if (locKind === 3) {
          // Explicit null column -> coerced to 0
          const line = (nextRand() % 30) + 1;
          const built = buildDiagnostic({
            ruleName,
            descriptor: {
              loc: { line, column: null } as never,
              message: `m${j}`,
            },
            text: dummyText,
            messages: {},
            fixer,
            collectFixes: false,
            suggestionsMode: 'off',
            lsoCache: lso,
          });
          if (built) diagnostics.push(built);
        } else {
          // Exact tie probe on an existing directive's (startLine, startColumn)
          const refDir = directives.length > 0 ? pick(directives) : undefined;
          const line = refDir ? refDir.startLine : 1;
          const col = refDir ? refDir.startColumn + ((nextRand() % 3) - 1) : 0;
          const built = buildDiagnostic({
            ruleName,
            descriptor: { loc: { line, column: col }, message: `m${j}` },
            text: dummyText,
            messages: {},
            fixer,
            collectFixes: false,
            suggestionsMode: 'off',
            lsoCache: lso,
          });
          if (built) diagnostics.push(built);
        }
      }

      const useEmptyLso = caseIdx % 37 === 0;
      const effectiveLso = useEmptyLso ? [] : lso;
      const actual = applyDisableDirectives({
        directives,
        diagnostics,
        lineStartOffsets: effectiveLso,
      });
      const expected = referenceApplyDisableDirectives({
        directives,
        diagnostics,
        lineStartOffsets: effectiveLso,
      });
      expect(actual).toEqual(expected);
    }
  });
});

describe('buildDiagnostic: suggest messageId validation', () => {
  const fixer = makeFixer();
  const text = 'const x = 1;\n';
  const lso = buildLineStartOffsets(text);

  test('rejects inherited Object.prototype keys and empty/undefined own messages as suggest[].messageId', () => {
    for (const protoKey of [
      'toString',
      'valueOf',
      'constructor',
      '__proto__',
    ]) {
      expect(() =>
        buildDiagnostic({
          ruleName: 'test/rule',
          descriptor: {
            loc: { line: 1, column: 0 },
            message: 'problem',
            suggest: [{ messageId: protoKey, fix: () => null }],
          },
          text,
          messages: { realSuggestion: 'Use something else' },
          fixer,
          collectFixes: false,
          suggestionsMode: 'eager',
          lsoCache: lso,
        }),
      ).toThrow(TypeError);
    }

    for (const [key, messages] of [
      ['empty', { empty: '' }],
      ['undef', { undef: undefined as unknown as string }],
    ] as const) {
      expect(() =>
        buildDiagnostic({
          ruleName: 'test/rule',
          descriptor: {
            loc: { line: 1, column: 0 },
            message: 'problem',
            suggest: [{ messageId: key, fix: () => null }],
          },
          text,
          messages,
          fixer,
          collectFixes: false,
          suggestionsMode: 'eager',
          lsoCache: lso,
        }),
      ).toThrow(TypeError);
    }
  });

  test('accepts own messageId in messages for suggest[]', () => {
    const diag = buildDiagnostic({
      ruleName: 'test/rule',
      descriptor: {
        loc: { line: 1, column: 0 },
        message: 'problem',
        suggest: [
          {
            messageId: 'realSuggestion',
            fix: (f) => f.replaceTextRange([6, 7], 'y'),
          },
        ],
      },
      text,
      messages: { realSuggestion: 'Rename to y' },
      fixer,
      collectFixes: false,
      suggestionsMode: 'eager',
      lsoCache: lso,
    });
    expect(diag?.suggestions).toHaveLength(1);
    expect(diag?.suggestions?.[0]?.messageId).toBe('realSuggestion');
    expect(diag?.suggestions?.[0]?.desc).toBe('Rename to y');
  });

  test('accepts inherited nonempty string templates in messages for suggest[]', () => {
    const inheritedMessages = Object.assign(
      Object.create({ rename: 'Rename to {{target}}' }) as Record<
        string,
        string
      >,
      { problem: 'Check this' },
    );
    const diag = buildDiagnostic({
      ruleName: 'test/rule',
      descriptor: {
        loc: { line: 1, column: 0 },
        messageId: 'problem',
        suggest: [
          {
            messageId: 'rename',
            data: { target: 'y' },
            fix: (f) => f.replaceTextRange([6, 7], 'y'),
          },
        ],
      },
      text,
      messages: inheritedMessages,
      fixer,
      collectFixes: false,
      suggestionsMode: 'eager',
      lsoCache: lso,
    });
    expect(diag?.message).toBe('Check this');
    expect(diag?.suggestions).toHaveLength(1);
    expect(diag?.suggestions?.[0]?.messageId).toBe('rename');
    expect(diag?.suggestions?.[0]?.desc).toBe('Rename to y');
  });
});
