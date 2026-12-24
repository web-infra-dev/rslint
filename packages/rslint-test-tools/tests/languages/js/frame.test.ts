/** Final ESTree shape, positions, and decoded data ownership. */

import { describe, test, expect } from 'rstack/test';
import { parse as parseUpstream } from '@typescript-eslint/parser';
import { visitorKeys as upstreamVisitorKeys } from '@typescript-eslint/visitor-keys';
import {
  decodeFrame,
  FrameCancelled,
} from '../../../../rslint/src/languages/js/frame.js';
import {
  FRAME_FALLBACK_CHILD_KEYS,
  FRAME_SCHEMAS,
} from '../../../../rslint/src/languages/js/frame-schema.js';
import {
  getVisitorKeys,
  VISITOR_KEYS,
} from '../../../../rslint/src/languages/js/visitor-keys.js';
import { lintFile as lintFrame } from '../../../../rslint/src/eslint-plugin/linter/ecma-language-plugin.js';
import { projectFrame, projectSyntax } from './project-frame.js';

import {
  buildLineStartOffsets,
  buildUtf16ToByteMap,
} from '../../../../rslint/src/languages/js/positions.js';
import { buildTokens } from '../../../../rslint/src/languages/js/token-builder.js';
import type { ESTreeNode } from '../../../../rslint/src/languages/js/types.js';
import type { RuleContext } from '../../../../rslint/src/eslint-plugin/linter/context.js';
import { CONFORMANCE_CASES } from './conformance-cases.js';
import { parseReference } from './conformance-oracle.js';

// R2 regression. The runner internally uses UTF-16 code-unit offsets
// (matching JS string indexing + ESTree output), but the Go side
// passes the wire `startPos` to `scanner.GetECMALineAnd
// UTF16CharacterOfPosition`, whose `pos` parameter is UTF-8 BYTES.
// Without conversion at the IPC boundary, any file containing a
// multi-byte UTF-8 character (CJK, emoji, the `➜` symbol, etc.)
// reports diagnostic columns shifted back by N for every following
// diagnostic, where N = bytes_consumed_by_multi_byte_chars
// - utf16_units_consumed_by_them.
describe('buildUtf16ToByteMap (R2 UTF-16 → UTF-8 byte conversion)', () => {
  test('ASCII-only is identity', () => {
    const text = 'const x = 1;';
    const map = buildUtf16ToByteMap(text);
    expect(map[0]).toBe(0);
    expect(map[6]).toBe(6); // ` ` after `const`
    expect(map[text.length]).toBe(text.length);
  });

  test('3-byte UTF-8 char (➜ U+279C) shifts byte offsets by 2', () => {
    const text = '➜ab';
    const map = buildUtf16ToByteMap(text);
    expect(map[0]).toBe(0); // ➜ starts at byte 0
    expect(map[1]).toBe(3); // a starts at byte 3 (➜ is 3 bytes)
    expect(map[2]).toBe(4); // b
    expect(map[3]).toBe(5); // end sentinel
  });

  test('CJK chars (3 bytes each)', () => {
    const text = '中文a';
    const map = buildUtf16ToByteMap(text);
    expect(map[0]).toBe(0);
    expect(map[1]).toBe(3);
    expect(map[2]).toBe(6); // a
    expect(map[3]).toBe(7); // end
  });

  test('surrogate pair (emoji, 4 UTF-8 bytes) maps both halves to start byte', () => {
    const text = '😀ab'; // 😀 U+1F600 = surrogate pair in UTF-16
    expect(text.length).toBe(4); // 2 surrogate units + 2 ASCII
    const map = buildUtf16ToByteMap(text);
    expect(map[0]).toBe(0); // high surrogate → byte 0
    expect(map[1]).toBe(0); // low surrogate → also byte 0 (mid of 4-byte seq)
    expect(map[2]).toBe(4); // a
    expect(map[3]).toBe(5); // b
    expect(map[4]).toBe(6); // end
  });

  test('matches manual TextEncoder count for arbitrary mixed text', () => {
    const text = '// ➜ 中文 😀\nconst x = "草";';
    const map = buildUtf16ToByteMap(text);
    // End sentinel must equal the UTF-8 byte length.
    expect(map[text.length]).toBe(new TextEncoder().encode(text).length);
    // Every map[i] must equal the UTF-8 byte length of `text.slice(0, i)`.
    // Spot-check a handful of indices.
    for (const i of [0, 3, 5, 8, text.length]) {
      const sliceBytes = new TextEncoder().encode(text.slice(0, i)).length;
      expect(map[i]).toBe(sliceBytes);
    }
  });
});

describe('R2: ESTree UTF-16 offset → Go-friendly UTF-8 byte offset', () => {
  test('diagnostic startPos is in UTF-8 bytes after lintFile drains', async () => {
    // We exercise the runner end-to-end (lintFile path) to confirm
    // the byte conversion happens at the IPC boundary, not just in
    // the helper. Source: 2 leading lines with `➜` (3 UTF-8 bytes
    // each, 1 utf-16 unit each) so byte/utf-16 indices diverge by 4
    // before line 3.
    const text = '// ➜\n// ➜\n    let z = null;\n';
    const { lintFile } = await import('../../eslint-plugin/project-frame.js');
    // Stub unicorn/no-null in a hand-rolled plugin map. The rule
    // implementation is the simplest possible: report on every
    // `Literal` whose `value` is null.
    const stub = {
      meta: { name: 'stub/no-null' },
      create(
        // eslint-disable-next-line @typescript-eslint/no-explicit-any
        ctx: any,
      ) {
        return {
          Literal(node: { value: unknown }) {
            if (node.value === null) {
              ctx.report({ node, message: 'no null' });
            }
          },
        };
      },
    };
    const result = lintFile(
      {
        filePath: 'enc.ts',
        text,
        rules: { 'stub/no-null': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      {
        plugins: [],
        rules: new Map<string, unknown>([['stub/no-null', stub]]),
      },
    );

    expect(result.diagnostics.length).toBe(1);
    const d = result.diagnostics[0];
    // The `null` literal sits on line 3 at utf-16 col 12 (1-based) /
    // byte col 12 within line 3 (no multi-byte chars on line 3
    // itself). What we care about: startPos points at UTF-8 byte
    // offset of `n` of `null`, NOT the UTF-16 idx.
    //
    // Compute expected byte offset manually:
    //   `// ➜\n` = `/`+`/`+` `+`➜`(3)+`\n` = 7 bytes
    //   `// ➜\n` again = 7 bytes (total 14)
    //   `    let z = ` = 12 bytes (4 spaces + `let z = `)
    //   total = 26 bytes → byte offset of `n` of null
    const expectedByte = 26;
    expect(d.startPos).toBe(expectedByte);
    expect(d.endPos).toBe(expectedByte + 4); // null = 4 bytes ASCII

    // UTF-16 alternative would have been 22 (4 fewer than 26). Pin
    // that the runner ISN'T reporting that.
    expect(d.startPos).not.toBe(22);
  });
});

// ── buildLineStartOffsets — every ECMAScript LineTerminator ──────
//
// Spec § 11.3 LineTerminator: LF, CR, CRLF (one terminator), LS, PS.
// Pre-fix this function only split on LF, so files using any of the
// other terminators got wrong `node.loc.line` for every node after
// the missed break — and disagreed with `sourceCode.getLocFromIndex`
// (which used a separate fuller implementation). Both surfaces now
// share this one implementation; the tests below pin every
// terminator family.

describe('buildLineStartOffsets — ECMAScript line terminators', () => {
  test('LF alone produces one offset per line', () => {
    expect(buildLineStartOffsets('a\nb\nc')).toEqual([0, 2, 4]);
  });

  test('CRLF counts as ONE terminator (not two)', () => {
    expect(buildLineStartOffsets('a\r\nb\r\nc')).toEqual([0, 3, 6]);
  });

  test('bare CR (legacy Mac files) counts as a terminator', () => {
    expect(buildLineStartOffsets('a\rb\rc')).toEqual([0, 2, 4]);
  });

  test('U+2028 (LINE SEPARATOR) counts as a terminator', () => {
    expect(buildLineStartOffsets('a b')).toEqual([0, 2]);
  });

  test('U+2029 (PARAGRAPH SEPARATOR) counts as a terminator', () => {
    expect(buildLineStartOffsets('a b')).toEqual([0, 2]);
  });

  test('mixed terminators in one file all contribute offsets', () => {
    const offsets = buildLineStartOffsets('a\nb\rc\r\nd e f');
    // 6 lines: starts at 0, after a-LF, after b-CR, after c-CRLF,
    // after d-LS, after e-PS.
    expect(offsets).toEqual([0, 2, 4, 7, 9, 11]);
  });

  test('SourceCode and decoded nodes share line positions across terminators', async () => {
    const { createSourceCode } =
      await import('../../../../rslint/src/eslint-plugin/source-code/source-code.js');
    for (const terminator of ['\n', '\r\n', '\r', '\u2028', '\u2029']) {
      const text = `const first = 1;${terminator}const next = 2;`;
      const decoded = projectSyntax('lines.js', text);
      const sourceCode = createSourceCode({
        text: decoded.text,
        ast: decoded.ast,
        hasBOM: decoded.hasBOM,
        scopeManagerFactory: () => null,
      });
      const next = (decoded.ast.body as ESTreeNode[])[1];
      expect(next.loc.start).toEqual({ line: 2, column: 0 });
      expect(sourceCode.getLocFromIndex(next.range[0])).toEqual(next.loc.start);
      expect(sourceCode.getIndexFromLoc({ line: 2, column: 0 })).toBe(
        next.range[0],
      );
    }
  });
});

// ─────────────────────────────────────────────────────────────────────
// The decoder derives loc from projected source ranges.
// ─────────────────────────────────────────────────────────────────────

describe('frame decoder — derives loc', () => {
  test('decoder adds loc with correct line/column', () => {
    const text = 'const x = 1;\nconst y = 2;';
    const parsed = projectSyntax('a.ts', text, 'module');
    const ast = parsed.ast as ESTreeNode;
    const decl = (ast as unknown as { body: Array<Record<string, unknown>> })
      .body[1];
    // The decoder materializes range and loc from the columns.
    expect(decl.range).toEqual([13, 25]);
    const lso = buildLineStartOffsets(text);

    expect(decl.loc).toEqual({
      start: { line: 2, column: 0 },
      end: { line: 2, column: 12 },
    });
  });
});

// Compare all rule-visible child structure, ranges and scalar values with the
// canonical TypeScript ESTree contract. Deprecated parser aliases are excluded,
// as is TypeScript's internal `id` counter that upstream's generic deeplyCopy
// conversion copies onto node types without canonical visitor keys.
function canonical(value: unknown): unknown {
  if (value == null) return null;
  if (value instanceof RegExp) return String(value);
  if (typeof value === 'bigint') return `${value}n`;
  if (Array.isArray(value)) return value.map(canonical);
  if (typeof value !== 'object') return value;
  const node = value as Record<string, unknown>;
  const result: Record<string, unknown> = {};
  const type = typeof node.type === 'string' ? node.type : undefined;
  const fields = type
    ? FRAME_SCHEMAS.find(([name]) => name === type)?.[1]
    : undefined;
  const fallback =
    type !== undefined && Object.hasOwn(FRAME_FALLBACK_CHILD_KEYS, type);
  const descriptors = Object.getOwnPropertyDescriptors(node);
  const publicFields = Object.keys(node).filter(
    (key) =>
      !descriptors[key].get &&
      descriptors[key].value !== undefined &&
      !['parent', 'start', 'end', 'loc', 'tokens', 'comments'].includes(key) &&
      !(fallback && key === 'id'),
  );
  for (const key of fields
    ? new Set(['type', 'range', ...fields, ...publicFields])
    : publicFields) {
    if (key.startsWith('$')) continue;
    result[key] = canonical(node[key]);
  }
  if (type === 'Literal' && node.regex) result.regex = canonical(node.regex);
  if (type === 'TemplateElement') result.value = canonical(node.value);
  return result;
}

function projectedChildKeys(type: string): readonly string[] {
  return VISITOR_KEYS[type] ?? FRAME_FALLBACK_CHILD_KEYS[type];
}

// Upstream visitor keys, or the frame fallback for types that upstream builds
// with deeplyCopy. That fallback must list exactly the node-valued keys that
// ESLint's getKeys fallback finds on the upstream node.
function referenceChildKeys(reference: ESTreeNode): readonly string[] {
  const keys = upstreamVisitorKeys[reference.type];
  if (keys) return keys;
  const fallback = FRAME_FALLBACK_CHILD_KEYS[reference.type];
  if (!fallback)
    throw new Error(`missing upstream visitor keys: ${reference.type}`);
  const record = reference as unknown as Record<string, unknown>;
  const isNode = (value: unknown): boolean =>
    value != null &&
    typeof value === 'object' &&
    typeof (value as { type?: unknown }).type === 'string';
  expect(
    getVisitorKeys(record).filter((key) => {
      const value = record[key];
      return Array.isArray(value) ? value.some(isNode) : isNode(value);
    }),
  ).toEqual(fallback);
  return fallback;
}

describe('Go projection matches canonical ESTree', () => {
  const cases = [
    'const {source: local = 1, [key]: other = 2, nested: {value} = fallback} = input; function f({source: local = 1}) {} const [item = 1] = list;',
    '// 😀\nclass C { private /* constructor in trivia */ constructor /* ( */ () {} } class D { protected\nconstructor() {} }',
    'class C { private constructor(x: number); private constructor(x: number) {} }',
    String.raw`class C { "constructor"() {} } class D { 'constr\u0075ctor'() {} }`,
    'class C { static constructor() {} static "constructor"() {} }',
    'function f(...xs: string[]) {} function g(x?: number, y: number = 1) {} class C { constructor(public readonly x: number = 1) {} }',
    'abstract class C<T> extends Base<T> implements ns.I<T> { abstract f(x?: T): T; accessor x = 1; readonly y!: T; constructor(public a: T) {} static { init() } get z() { return this.y; } set z(v:T) {} }',
    'export interface I<T extends string = string> extends ns.Base<T> { readonly x?: T; f<U>(x: U): T; [key: string]: T; new(x: T): I<T> } type A<T> = { -readonly [K in keyof T as K]-?: T[K] }; type B = (x: number) => string; type C = [a: string, ...rest: number[], b?: string]; type D<T> = T extends infer U ? U : never; type E = (string | null); type G = new<T>(x:T) => I<T>;',
    "import type { Foo as F } from 'a'; export type { F }; export * as ns from 'a'; export as namespace N; import X = require('x'); export = X; namespace A.B { export const x = 1 } enum E { A, B = 2 } declare module 'a' {} declare global { interface A {} }",
    "import x, * as y from 'a'; import {default as a, b as c, type D} from 'b' with {type:'json'}; export {c as d}; export {a} from 'b'; const p = import('b', {with:{type:'json'}}); type T = typeof import('a').X; type U = import('a', {with:{'resolution-mode':'import'},}).X<string>;",
    'using a = f(); await using b = g(); class C { #x = 1; static accessor y: number = 1; f<T>(x:T):T { return x } } const x = f<string>; const y = a?.b!.c?.<number>(1);',
    'const {a, b = 1, c: d, ...rest}: T = obj; const [a,,...b]:T = values; ({x = 1, y:z} = obj); for ({x} of values) {} const f = ({x}:T = v, ...rest: T[]) => x;',
    "'use strict'; const x = (a?.b).c; const o = { f() {}, get x() {}, set x(v) {}, async *g() {} }; 'late'; if (a) { 'not strict'; } function f(){ '\\x75se strict'; return 1; }",
    "const x = `a${ `b${c}` }d`; tag`\\unicode`; const r = /a[\\/]/giu; const n = 0x20000000000001; const b = 0x10n; const s = '\\uD800'; type T = `foo-${number}`;",
    'export default interface I {} export type T = number; function f(x?) {} type F = (x: /* comment */ number) => /* comment */ string; class C { f /* < ( */ <T /* comment */ >(x:T):T { return x } }',
    'function f(x: unknown): x is string { return true } function g(x:unknown): asserts x is string {} function h(x): asserts x {} interface I { f(x: unknown): x is string }',
    'declare function f<T>(x:T):T; function f(x:number):number; function f(x:number){ return x } declare abstract class C { abstract accessor foo:string; abstract get bar(): string; abstract set bar(v: string); private x?: number; override f() {} } type U<T> = { [K in keyof T]+?: T[K] };',
    '@foo export class C { @dec x = 1; constructor(@dec public readonly p: number) {} @dec f(@dec x: number) {} } export default abstract class A {} declare namespace A.B.C { export interface D {} }',
    'type A = unique symbol; type B = readonly [a?: string, ...b: number[]]; type C = typeof ns.x<string>; type D = { (x:number): void; <T>(x:T):T; readonly [x: string]: T; get x(): string; set x(v: string); }; type E = this;',
    "import defer * as ns from 'a'; const x = import('a');",
  ];
  for (const [index, text] of cases.entries()) {
    test(`syntax matrix ${index + 1}`, () => {
      const actual = projectSyntax('matrix.ts', text).ast;
      const expected = parseUpstream(text, {
        filePath: 'matrix.ts',
        sourceType: 'module',
        range: true,
        loc: true,
      });
      expect(canonical(actual)).toEqual(canonical(expected));
      const stack = [actual];
      while (stack.length) {
        const node = stack.pop()! as ESTreeNode & Record<string, unknown>;
        for (const key of projectedChildKeys(node.type)) {
          const value = node[key];
          for (const child of Array.isArray(value) ? value : [value]) {
            if (child == null) continue;
            expect((child as ESTreeNode).parent).toBe(node);
            stack.push(child as ESTreeNode);
          }
        }
      }
    });
  }
});

describe('systematic AST conformance', () => {
  test('the corpus exercises every projected node schema', () => {
    const types = new Set<string>();
    const visit = (node: ESTreeNode): void => {
      types.add(node.type);
      for (const key of referenceChildKeys(node)) {
        const value = node[key];
        for (const child of Array.isArray(value) ? value : [value]) {
          if (child != null) visit(child as ESTreeNode);
        }
      }
    };
    for (const fixture of CONFORMANCE_CASES)
      visit(parseReference(fixture) as unknown as ESTreeNode);
    expect(
      FRAME_SCHEMAS.map(([type]) => type).filter((type) => !types.has(type)),
    ).toEqual([]);
  });
  test.each(CONFORMANCE_CASES)('$name', (fixture) => {
    const actual = projectSyntax(
      fixture.filePath,
      fixture.text,
      fixture.sourceType,
    ).ast;
    const expected = parseReference(fixture);
    expect(canonical(actual)).toEqual(canonical(expected));
    const visit = (node: ESTreeNode, reference: ESTreeNode): void => {
      expect(node.type).toBe(reference.type);
      expect(node.loc).toEqual(reference.loc);
      const keys = referenceChildKeys(reference);
      expect([...projectedChildKeys(node.type)].sort()).toEqual(
        [...keys].sort(),
      );
      for (const key of keys) {
        const children = node[key];
        const expectedChildren = reference[key];
        if (Array.isArray(expectedChildren)) {
          expect(Array.isArray(children)).toBe(true);
          expect((children as unknown[]).length).toBe(expectedChildren.length);
          for (const [index, child] of expectedChildren.entries()) {
            if (child == null) continue;
            expect((children as ESTreeNode[])[index].parent).toBe(node);
            visit((children as ESTreeNode[])[index], child as ESTreeNode);
          }
        } else if (expectedChildren != null) {
          expect((children as ESTreeNode).parent).toBe(node);
          visit(children as ESTreeNode, expectedChildren as ESTreeNode);
        }
      }
    };
    visit(actual, expected as unknown as ESTreeNode);
  });
});

describe('projected ranges used by plugin diagnostics and fixes', () => {
  const cases = [
    {
      text: '// 😀\nconst { source: local = 1 } = input;',
      selector: 'AssignmentPattern',
      target: 'local = 1',
      replacement: 'local',
      expected: '// 😀\nconst { source: local } = input;',
    },
    {
      text: 'const { [key]: local = 1 } = input;',
      selector: 'AssignmentPattern',
      target: 'local = 1',
      replacement: 'local',
      expected: 'const { [key]: local } = input;',
    },
    {
      text: 'const [local = 1] = input;',
      selector: 'AssignmentPattern',
      target: 'local = 1',
      replacement: 'local',
      expected: 'const [local] = input;',
    },
    {
      text: '// 😀\nclass C { private /* constructor */ constructor() {} }',
      selector: 'MethodDefinition[kind="constructor"]',
      target: 'constructor',
      replacement: '"constructor"',
      expected:
        '// 😀\nclass C { private /* constructor */ "constructor"() {} }',
    },
    {
      text: 'const valid = left >= right;',
      selector: 'BinaryExpression',
      target: '>=',
      replacement: '>',
      expected: 'const valid = left > right;',
    },
    {
      text: '// 😀\n(a, b), c;',
      selector: 'ExpressionStatement > SequenceExpression',
      target: 'a, b',
      replacement: 'selected',
      expected: '// 😀\n(selected), c;',
    },
  ];
  test.each(cases)('$text', async (fixture) => {
    const { lintFile } = await import('../../eslint-plugin/project-frame.js');
    const result = lintFile(
      {
        filePath: 'ranges.ts',
        text: fixture.text,
        rules: { 'probe/range': { options: [] } },
        collectFixes: true,
        suggestionsMode: 'off',
      },
      {
        plugins: [],
        rules: new Map([
          [
            'probe/range',
            {
              meta: { fixable: 'code' },
              create(ctx: RuleContext) {
                return {
                  [fixture.selector](candidate: ESTreeNode) {
                    const node =
                      candidate.type === 'MethodDefinition'
                        ? (candidate.key as ESTreeNode)
                        : candidate.type === 'BinaryExpression'
                          ? (ctx.sourceCode.getFirstTokenBetween(
                              candidate.left as ESTreeNode,
                              candidate.right as ESTreeNode,
                            )! as unknown as ESTreeNode)
                          : candidate.type === 'SequenceExpression'
                            ? (candidate.expressions as ESTreeNode[])[0]
                            : candidate;
                    expect(ctx.sourceCode.getText(node)).toBe(fixture.target);
                    ctx.report({
                      node,
                      message: 'selected range',
                      fix: (fixer) =>
                        fixer.replaceText(node, fixture.replacement),
                    });
                  },
                };
              },
            },
          ],
        ]),
      },
    );
    expect(result.diagnostics).toHaveLength(1);
    const start = Buffer.byteLength(
      fixture.text.slice(0, fixture.text.lastIndexOf(fixture.target)),
    );
    const end = start + Buffer.byteLength(fixture.target);
    expect(result.diagnostics[0].startPos).toBe(start);
    expect(result.diagnostics[0].endPos).toBe(end);
    expect(result.fixes).toEqual([
      { range: [start, end], text: fixture.replacement },
    ]);
    const bytes = Buffer.from(fixture.text);
    const applied = Buffer.concat([
      bytes.subarray(0, start),
      Buffer.from(result.fixes[0].text),
      bytes.subarray(end),
    ]).toString();
    expect(applied).toBe(fixture.expected);
    expect(() =>
      parseUpstream(applied, { filePath: 'ranges.ts' }),
    ).not.toThrow();
  });

  test('JSX attribute boundaries preserve subsequent tokens and comments', async () => {
    const { lintFile } = await import('../../eslint-plugin/project-frame.js');
    const text = String.raw`const e = <A value="\" />; /* after */ next();`;
    let visited = false;
    const result = lintFile(
      {
        filePath: 'attribute.jsx',
        text,
        rules: { 'probe/tokens': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      {
        plugins: [],
        rules: new Map([
          [
            'probe/tokens',
            {
              create(ctx: RuleContext) {
                return {
                  JSXOpeningElement(node: ESTreeNode) {
                    visited = true;
                    const attributes = node.attributes as ESTreeNode[];
                    const value = attributes[0].value as ESTreeNode;
                    expect(ctx.sourceCode.getText(value)).toBe(String.raw`"\"`);
                    expect(ctx.sourceCode.getTokenAfter(value)!.value).toBe(
                      '/',
                    );
                    expect(ctx.sourceCode.getLastToken(node)!.value).toBe('>');
                    const comments = ctx.sourceCode.getAllComments();
                    expect(comments.map((comment) => comment.value)).toEqual([
                      ' after ',
                    ]);
                    expect(
                      ctx.sourceCode.getTokenAfter(node, { skip: 1 })!.value,
                    ).toBe('next');
                    expect(
                      ctx.sourceCode.getTokenAfter(node, { skip: 1 })!.loc.start
                        .column,
                    ).toBe(text.indexOf('next'));
                  },
                };
              },
            },
          ],
        ]),
      },
    );
    expect(visited).toBe(true);
    expect(result.ruleErrors ?? []).toEqual([]);
  });
});

test('parenthesized constructor instantiation retains its own type arguments', () => {
  const ast = projectSyntax('file.ts', 'new (f<T>)(x)').ast as ESTreeNode & {
    body: Array<{ expression: Record<string, unknown> }>;
  };
  const node = ast.body[0].expression;
  const callee = node.callee as ESTreeNode;
  expect(callee.type).toBe('TSInstantiationExpression');
  expect(node.typeArguments).toBeUndefined();
  expect((callee.typeArguments as ESTreeNode).type).toBe(
    'TSTypeParameterInstantiation',
  );
});

describe('decoded data ownership', () => {
  test('invalid source bytes preserve compiler code units and original fix offsets', () => {
    for (const [invalid, value] of [
      [Buffer.from([0x80]), '\ufffd'],
      [Buffer.from([0xe2, 0x82]), '\ufffd\ufffd'],
      [Buffer.from([0xed, 0xa0, 0x80]), '\ud800'],
    ] as const) {
      const prefix = Buffer.from('/* café 😀 ');
      const source = Buffer.concat([
        prefix,
        invalid,
        Buffer.from(' */ const bad = "'),
        invalid,
        Buffer.from('";\n'),
      ]);
      const expected = `/* café 😀 ${value} */ const bad = "${value}";\n`;
      const frame = projectFrame('file.js', source);
      const decoded = decodeFrame(frame);
      expect(decoded.text).toBe(expected);
      const declaration = (decoded.ast.body as ESTreeNode[])[0];
      const binding = (declaration.declarations as ESTreeNode[])[0];
      expect((binding.init as ESTreeNode).value).toBe(value);
      let observed = '';
      const result = lintFrame(
        {
          filePath: 'file.js',
          frame,
          rules: { 'probe/rename': { options: [] } },
          collectFixes: true,
          suggestionsMode: 'off',
        },
        {
          plugins: [],
          rules: new Map([
            [
              'probe/rename',
              {
                meta: { fixable: 'code' },
                create(ctx: RuleContext) {
                  observed = ctx.sourceCode.text;
                  expect(ctx.sourceCode.getAllComments()[0].value).toBe(
                    ` café 😀 ${value} `,
                  );
                  return {
                    'Identifier[name="bad"]'(node: ESTreeNode) {
                      expect(ctx.sourceCode.getText(node)).toBe('bad');
                      ctx.report({
                        node,
                        message: 'rename',
                        fix: (fixer) => fixer.replaceText(node, 'good'),
                      });
                    },
                  };
                },
              },
            ],
          ]),
        },
      );
      expect(result.parseError).toBeUndefined();
      expect(result.ruleErrors).toBeUndefined();
      expect(observed).toBe(expected);
      const start = source.indexOf('bad');
      expect(result.diagnostics).toHaveLength(1);
      expect(result.diagnostics[0].startPos).toBe(start);
      expect(result.diagnostics[0].endPos).toBe(start + 3);
      expect(result.fixes).toEqual([
        { range: [start, start + 3], text: 'good' },
      ]);
      const applied = Buffer.concat([
        source.subarray(0, start),
        Buffer.from('good'),
        source.subarray(start + 3),
      ]);
      expect(applied.subarray(0, start)).toEqual(source.subarray(0, start));
      expect(applied.subarray(start + 4)).toEqual(source.subarray(start + 3));
      const wrapped = lintFrame(
        {
          filePath: 'file.js',
          frame,
          rules: { 'probe/wrap': { options: [] } },
          collectFixes: true,
          suggestionsMode: 'eager',
        },
        {
          plugins: [],
          rules: new Map([
            [
              'probe/wrap',
              {
                meta: { fixable: 'code', hasSuggestions: true },
                create(ctx: RuleContext) {
                  return {
                    VariableDeclaration(node: ESTreeNode) {
                      ctx.report({
                        node,
                        message: 'wrap',
                        fix: (fixer) => [
                          fixer.insertTextBefore(node, '{'),
                          fixer.insertTextAfter(node, '}'),
                        ],
                        suggest: [
                          {
                            desc: 'wrap',
                            fix: function* (fixer) {
                              yield fixer.insertTextBefore(node, '{');
                              yield fixer.insertTextAfter(node, '}');
                            },
                          },
                        ],
                      });
                    },
                  };
                },
              },
            ],
          ]),
        },
      );
      expect(wrapped.ruleErrors).toBeUndefined();
      expect(wrapped.fixes).toHaveLength(1);
      const parts = [
        { text: '{' },
        { sourceRange: [source.indexOf('const'), source.indexOf(';') + 1] },
        { text: '}' },
      ];
      expect(wrapped.diagnostics[0].fixes?.[0].parts).toEqual(parts);
      expect(wrapped.diagnostics[0].suggestions?.[0].fixes?.[0].parts).toEqual(
        parts,
      );
      frame.fill(0);
      expect(decoded.text).toBe(expected);
      expect(decoded.utf16ToByte?.[expected.indexOf('bad')]).toBe(start);
    }
  });

  test('literal values materialize as JavaScript RegExp, BigInt and UTF-16 strings', () => {
    const { ast } = projectSyntax(
      'file.js',
      String.raw`const values = [/ab+c/gi, /\u{1f600}/u, 123n, 0x1Fn, null, "\uD800"];`,
    );
    const declaration = (ast.body as ESTreeNode[])[0];
    const initializer = (declaration.declarations as ESTreeNode[])[0]
      .init as ESTreeNode;
    const elements = initializer.elements as ESTreeNode[];
    for (const index of [0, 1])
      expect(elements[index].value).toBeInstanceOf(RegExp);
    expect(elements[0].value).toEqual(/ab+c/gi);
    expect(elements[1].value).toEqual(/\u{1f600}/u);
    expect(elements[2].value).toBe(123n);
    expect(elements[3].value).toBe(31n);
    expect(elements[4].value).toBeNull();
    expect(elements[5].value).toBe('\uD800');
  });

  test('a shared empty wire list decodes into independent mutable arrays', () => {
    const { ast } = projectSyntax(
      'file.ts',
      'const first = 1; const second = 2;',
    );
    const program = ast as ESTreeNode & {
      body: Array<{
        declarations: Array<{ id: { decorators: unknown[] } }>;
      }>;
    };
    const first = program.body[0].declarations[0].id.decorators;
    const second = program.body[1].declarations[0].id.decorators;
    expect(first).toEqual([]);
    expect(second).toEqual([]);
    expect(first).not.toBe(second);
    first.push('retained');
    expect(second).toEqual([]);
  });

  test('schema constructors produce mutable plain objects with absent optional fields', () => {
    const original = projectFrame(
      'file.js',
      "const name = 'stable😀'; function read(value) { return value + name; } const pattern = /a/g; const cooked = `text${name}`;",
    );
    const storage = new Uint8Array(original.length + 11);
    storage.set(original, 7);
    const bytes = storage.subarray(7, 7 + original.length);
    const { ast } = decodeFrame(bytes);
    const visit = (node: ESTreeNode): void => {
      expect(Object.getPrototypeOf(node)).toBe(Object.prototype);
      for (const key of Object.keys(node)) {
        const descriptor = Object.getOwnPropertyDescriptor(node, key)!;
        expect(descriptor.writable).toBe(true);
        expect(descriptor.enumerable).toBe(true);
        expect(descriptor.configurable).toBe(true);
      }
      if (node.type === 'Identifier') {
        expect(Object.hasOwn(node, 'typeAnnotation')).toBe(false);
        expect(Object.hasOwn(node, 'optional')).toBe(false);
        if (node.name === 'name')
          expect(Object.hasOwn(node, 'decorators')).toBe(false);
      }
      for (const key of VISITOR_KEYS[node.type]) {
        const value = node[key];
        const children = Array.isArray(value) ? value : [value];
        for (const child of children) {
          if (!child) continue;
          expect((child as ESTreeNode).parent).toBe(node);
          visit(child as ESTreeNode);
        }
      }
    };
    visit(ast);
    expect(Object.hasOwn(ast, 'parent')).toBe(true);
    expect(ast.parent).toBeNull();
    expect(Object.getOwnPropertyDescriptor(ast, 'parent')).toEqual({
      value: null,
      writable: true,
      enumerable: true,
      configurable: true,
    });
    bytes.fill(0);
    expect(ast.type).toBe('Program');
    const program = ast as ESTreeNode & {
      body: Array<{
        declarations: Array<{ id: { name: string }; init: { value: string } }>;
      }>;
    };
    expect(program.body[0].declarations[0].id.name).toBe('name');
    expect(program.body[0].declarations[0].init.value).toBe('stable😀');
    ast.type = 'retained';
    expect(ast.type).toBe('retained');
  });

  test('decodes long UTF-16 values across chunks without changing code units', () => {
    const value = 'a'.repeat(4095) + '\ud800\udc00\udfff' + 'b'.repeat(4096);
    const decoded = projectSyntax(
      'file.ts',
      `const value = ${JSON.stringify(value)};`,
    );
    const program = decoded.ast as ESTreeNode & {
      body: Array<{ declarations: Array<{ init: { value: string } }> }>;
    };
    expect(program.body[0].declarations[0].init.value).toBe(value);
  });

  test('decodes source spans across UTF-8 chunk boundaries into owned strings', () => {
    const value = 'é'.repeat(4095) + '😀世界' + 'é'.repeat(4096);
    const bytes = projectFrame('file.ts', `const value = '${value}';`);
    const decoded = decodeFrame(bytes);
    const program = decoded.ast as ESTreeNode & {
      body: Array<{
        declarations: Array<{ init: { value: string; raw: string } }>;
      }>;
    };
    bytes.fill(0);
    expect(program.body[0].declarations[0].init.value).toBe(value);
    expect(program.body[0].declarations[0].init.raw).toBe(`'${value}'`);
  });

  test('retained AST and token columns own their data after the frame is overwritten', () => {
    const text = "const s = '\\uD800'; const n = 0x10n; // hi\n";
    const bytes = projectFrame('file.ts', text);
    const padded = Buffer.concat([Buffer.alloc(7), bytes, Buffer.alloc(9)]);
    const decoded = decodeFrame(padded.subarray(7, 7 + bytes.length));
    const saved = canonical(decoded.ast);
    const tokens = [...decoded.tokenStarts];
    padded.fill(0);
    expect(decoded.text).toBe(text);
    expect(canonical(decoded.ast)).toEqual(saved);
    expect([...decoded.tokenStarts]).toEqual(tokens);
    expect(decoded.comments[0].value).toBe(' hi');
  });

  test('handles import(null), parenthesized import() literals, non-literal import() tokens, JS JSDoc skips, and TS vs JS template raw', () => {
    const tsDecoded = projectSyntax(
      'file.ts',
      'type D = import(null); type P = import(("./m")).Foo; type PN = import((null)).Foo; type PO = import(("./m"), { with: { type: "json" } }).Foo;',
    );
    const tsBody = tsDecoded.ast.body as ESTreeNode[];
    const importD = tsBody[0].typeAnnotation as ESTreeNode;
    const importP = tsBody[1].typeAnnotation as ESTreeNode;
    const importPN = tsBody[2].typeAnnotation as ESTreeNode;
    const importPO = tsBody[3].typeAnnotation as ESTreeNode;
    expect(importD.type).toBe('TSImportType');
    expect(importD.source).toBeUndefined();
    expect(importP.type).toBe('TSImportType');
    expect((importP.source as ESTreeNode).value).toBe('./m');
    expect(importPN.source).toBeUndefined();
    expect((importPO.source as ESTreeNode).value).toBe('./m');
    expect((importPO.options as ESTreeNode).type).toBe('ObjectExpression');

    // A non-literal import() argument stays behind upstream's deprecated,
    // non-visited `argument` getter; its tokens still classify like upstream.
    for (const text of [
      "type Name = 'pkg'; type T = import(Name);",
      "type Name = 'pkg'; type T = import((Name)).Foo;",
      'type T = import(`a${string}b`); const after = 1; // comment',
      'type T = import((`a${string}b`)).Foo;',
    ]) {
      const decoded = projectSyntax('file.ts', text);
      const importType = (decoded.ast.body as ESTreeNode[])
        .map((statement) => statement.typeAnnotation as ESTreeNode | undefined)
        .find((annotation) => annotation?.type === 'TSImportType')!;
      expect(importType.source).toBeUndefined();
      expect('argument' in importType).toBe(false);
      const upstream = parseUpstream(text, {
        filePath: 'file.ts',
        range: true,
        tokens: true,
      });
      expect(
        [...decoded.tokenStarts].map((start, index) => [
          start,
          decoded.tokenEnds[index],
        ]),
      ).toEqual(upstream.tokens!.map((token) => token.range));
    }
    // Split JSDoc operators (`*=` -> `*` + `=`, prefix `??` -> `?` + `?`)
    // along the AST boundary so every token aligns with its node, including
    // after leading comments.
    for (const [text, expected] of [
      [
        'function f(x: *=1) {}',
        ['function', 'f', '(', 'x', ':', '*', '=', '1', ')', '{', '}'],
      ],
      [
        'function f(x: /*c*/ *=1) {}',
        ['function', 'f', '(', 'x', ':', '*', '=', '1', ')', '{', '}'],
      ],
      ['type T = ??number;', ['type', 'T', '=', '?', '?', 'number', ';']],
      ['type T = /*c*/ ??number;', ['type', 'T', '=', '?', '?', 'number', ';']],
    ] as const) {
      const decoded = projectSyntax('file.ts', text);
      expect(
        [...decoded.tokenStarts].map((start, index) =>
          text.slice(start, decoded.tokenEnds[index]),
        ),
      ).toEqual(expected);
    }

    // JSX inside an omitted import() type argument keeps its JSX token types.
    for (const text of [
      'type T = import({ [<Foo/>]: string })',
      'type T = import({ [<Foo.Bar<Baz> a:b="str" this={1}>text</Foo.Bar>]: string })',
    ]) {
      const decoded = projectSyntax('tag.tsx', text);
      const upstream = parseUpstream(text, {
        filePath: 'tag.tsx',
        range: true,
        tokens: true,
        ecmaFeatures: { jsx: true },
      });
      expect(
        buildTokens(
          decoded.tokenTypes,
          decoded.tokenStarts,
          decoded.tokenEnds,
          decoded.text,
          buildLineStartOffsets(decoded.text),
        ).map(({ type, range }) => ({ type, range })),
      ).toEqual(
        upstream.tokens!.map((token) => ({
          type: token.type,
          range: token.range,
        })),
      );
    }

    // Malformed empty options remain strict instead of emitting inverted spans.
    expect(() =>
      projectFrame('file.ts', 'type T = import(("./m"), { });'),
    ).toThrow();

    // Parenthesized LHS stays an expression (not a destructuring pattern).
    const lhsDecoded = projectSyntax('file.ts', '(([a]) = x);');
    const lhsExpr = (lhsDecoded.ast.body as ESTreeNode[])[0]
      .expression as ESTreeNode;
    expect((lhsExpr.left as ESTreeNode).type).toBe('ArrayExpression');

    const jsDecoded = projectSyntax(
      'file.js',
      '/** @typedef {number} T */\n"use strict";\n/** @implements {Foo} */ class C { /** @private */ constructor() {} }',
    );
    const jsBody = jsDecoded.ast.body as ESTreeNode[];
    expect(jsBody[0].directive).toBe('use strict');
    const cls = jsBody[1];
    const body = (cls.body as ESTreeNode).body as ESTreeNode[];
    expect(cls.implements).toBeUndefined();
    expect(body[0].type).toBe('MethodDefinition');
    expect((body[0].key as ESTreeNode).name).toBe('constructor');

    // TS preserves CRLF/CR in TemplateElement.value.raw; JS normalizes to LF.
    const tplCode = 'const s = `a\r\n${x}b\rc`;';
    const tsTpl = projectSyntax('file.ts', tplCode);
    const jsTpl = projectSyntax('file.js', tplCode);
    const getQuasiRaws = (ast: ESTreeNode): string[] => {
      const decl = (ast.body as ESTreeNode[])[0];
      const init = (decl.declarations as ESTreeNode[])[0].init as ESTreeNode;
      return (init.quasis as ESTreeNode[]).map(
        (q) => (q.value as { raw: string }).raw,
      );
    };
    expect(getQuasiRaws(tsTpl.ast)).toEqual(['a\r\n', 'b\rc']);
    expect(getQuasiRaws(jsTpl.ast)).toEqual(['a\n', 'b\nc']);
  });

  test('TSESTree option aligns JS and JSX AST and tokens with @typescript-eslint/parser', () => {
    const cases: Array<{
      filePath: string;
      sourceType: 'module' | 'script';
      text: string;
    }> = [
      {
        filePath: 'typed.js',
        sourceType: 'module',
        text: [
          '// leading comment',
          'export const identity = (value, { a } = {}, [b] = [], ...rest) => [value, a, b, rest];',
          'export const Example = class {',
          '  field = 1;',
          '  accessor prop = 2;',
          '  method(x, ...ys) { return [x, ys]; }',
          '};',
          'const kw = { static: 1, let: 2, yield: 3 };',
          'kw.static; kw.let; kw.yield;',
          String.raw`export const options = { st\u0061tic: true, l\u0065t: 2, y\u0069eld: 3, \u0069f: 4, tr\u0075e: 5, n\u0075ll: 6 };`,
          String.raw`const f\u006fo = 1; const b\u{61}r = 2;`,
          String.raw`class PrivateEsc { #f\u006fo = 1; m() { return this.#f\u006fo; } }`,
          'const tpl = `a\r\nb`;',
        ].join('\n'),
      },
      {
        filePath: 'script.js',
        sourceType: 'script',
        text: 'var let = 1, yield = 2, static = 3;',
      },
      {
        filePath: 'typed.jsx',
        sourceType: 'module',
        text: 'export const App = (props) => <><ns:tag a:b="1">a&amp;b\r\nc</ns:tag><this />{props}</>;',
      },
    ];

    for (const c of cases) {
      const decoded = projectSyntax(c.filePath, c.text, c.sourceType, true);
      const upstream = parseUpstream(c.text, {
        filePath: c.filePath,
        sourceType: c.sourceType,
        ecmaVersion: 'latest',
        range: true,
        tokens: true,
        ecmaFeatures: { jsx: c.filePath.endsWith('.jsx') },
      });
      expect(decoded.ast.range).toEqual(upstream.range);
      const gotTokens = buildTokens(
        decoded.tokenTypes,
        decoded.tokenStarts,
        decoded.tokenEnds,
        decoded.text,
        buildLineStartOffsets(decoded.text),
      ).map(({ type, value, range }) => ({ type, value, range }));
      const wantTokens = upstream.tokens!.map(({ type, value, range }) => ({
        type,
        value,
        range,
      }));
      expect(gotTokens).toEqual(wantTokens);
    }

    // Empty or malformed JSDoc @extends/@augments type arguments must not leak
    // bogus TSTypeParameterInstantiation nodes or abort TSESTree JS projection.
    for (const text of [
      '/** @extends {Base<>} */\nexport class Sub extends Base {}\n',
      '/** @extends {Base<} */\nexport class Sub extends Base {}\n',
      '/** @augments {Base<>} */\nexport class Sub extends Base {}\n',
      '/** @implements {Foo} */\nexport class Sub extends Base { /** @private */ constructor(a) { super(a); } }\n',
    ]) {
      const decoded = projectSyntax('jsdoc.js', text, 'module', true);
      const exportDecl = (decoded.ast.body as ESTreeNode[])[0];
      const cls = exportDecl.declaration as ESTreeNode;
      expect(cls.type).toBe('ClassDeclaration');
      expect(cls.decorators).toEqual([]);
      expect(cls.implements).toEqual([]);
      expect(cls.superTypeArguments).toBeUndefined();
    }
  });

  test('strips exactly one BOM and checks cancellation before reading an invalid lease', () => {
    const decoded = projectSyntax('file.ts', '\ufeff\ufeffconst x = 1;');
    expect(decoded.hasBOM).toBe(true);
    expect(decoded.text).toBe('\ufeffconst x = 1;');
    expect(decoded.ast.range[0]).toBe(1);
    const flag = new Int32Array(new SharedArrayBuffer(4));
    Atomics.store(flag, 0, 1);
    expect(() => decodeFrame(new Uint8Array(), flag)).toThrow(FrameCancelled);
    const result = lintFrame(
      {
        filePath: 'file.ts',
        frame: { lease: 0xffffffff, offset: 0, length: 1 },
        cancelFlag: flag,
        rules: {},
        collectFixes: false,
        suggestionsMode: 'off',
      },
      { plugins: [], rules: new Map() },
    );
    expect(result.cancelled).toBe(true);
    expect(result.parseError).toBeUndefined();
  });
});
