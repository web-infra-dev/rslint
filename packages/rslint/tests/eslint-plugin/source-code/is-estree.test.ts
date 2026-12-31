/**
 * `SourceCode#isESTree` mirrors ESLint v10's
 *   `this.isESTree = (ast.type === "Program")`
 * (eslint/lib/languages/js/source-code/source-code.js:316).
 *
 * The property exists so plugin rules that guard on it behave under rslint as
 * they do under ESLint. Stylistic's `indent` rule, for instance, bails with
 * `if (!isESTreeSourceCode(...)) return {}` — without this property it would
 * register zero listeners and silently report nothing. These tests pin the
 * exact predicate (the Program / non-Program split), not just a truthy value.
 */
import { describe, test, expect } from 'rstack/test';

import {
  createSourceCode,
  getEngineDisableDirectives,
  getEngineInlineScopeConfig,
} from '../../../src/eslint-plugin/source-code/source-code.js';
import { buildLineStartOffsets } from '../../../src/languages/js/positions.js';
import { makeScopeManagerFactory } from '../../../src/languages/js/scope-factory.js';
import type { ESTreeNode } from '../../../src/languages/js/types.js';

/** Minimal root node — only `type`/`range`/`loc` matter for `isESTree`. */
function mkRoot(type: string, text: string): ESTreeNode {
  return {
    type,
    range: [0, text.length],
    loc: {
      start: { line: 1, column: 0 },
      end: { line: 1, column: text.length },
    },
    start: 0,
    end: text.length,
  };
}

describe('SourceCode#isESTree', () => {
  test('is true when the AST root is a Program (ESTree-backed)', () => {
    const text = 'const x = 1;';
    const sc = createSourceCode({
      text,
      ast: mkRoot('Program', text),
      scopeManagerFactory: () => ({}),
    });
    expect(sc.isESTree).toBe(true);
  });

  test('is false when the AST root is not a Program', () => {
    const text = '{}';
    const sc = createSourceCode({
      text,
      ast: mkRoot('JSONProgram', text),
      scopeManagerFactory: () => ({}),
    });
    expect(sc.isESTree).toBe(false);
  });
});

function mkSpanNode(
  type: string,
  start: number,
  end: number,
  extra: Record<string, unknown> = {},
): ESTreeNode {
  return {
    type,
    range: [start, end],
    loc: {
      start: { line: 1, column: start },
      end: { line: 1, column: end },
    },
    start,
    end,
    ...extra,
  };
}

describe('SourceCode#getNodeByRangeIndex', () => {
  test('binary-searches monotonic child arrays (>= 16) and handles gaps/bounds', () => {
    // 32 monotonic statements at [0..3], [4..7], ..., [124..127] with 1-char gaps.
    const statements: ESTreeNode[] = [];
    const innerIds: ESTreeNode[] = [];
    for (let i = 0; i < 32; i++) {
      const base = i * 4;
      const id = mkSpanNode('Identifier', base + 1, base + 2, {
        name: `v${i}`,
      });
      const stmt = mkSpanNode('ExpressionStatement', base, base + 3, {
        expression: id,
      });
      id.parent = stmt;
      innerIds.push(id);
      statements.push(stmt);
    }
    const totalLen = 32 * 4;
    const text = 'x'.repeat(totalLen);
    const program = mkSpanNode('Program', 0, totalLen, { body: statements });
    for (const s of statements) s.parent = program;

    const sc = createSourceCode({
      text,
      ast: program,
      scopeManagerFactory: () => ({}),
    });

    // Out-of-range and NaN indices return null.
    expect(sc.getNodeByRangeIndex(-1)).toBeNull();
    expect(sc.getNodeByRangeIndex(totalLen)).toBeNull();
    expect(sc.getNodeByRangeIndex(Number.NaN)).toBeNull();

    // First pass populates WeakMap monotonicity cache; second pass reuses it.
    for (let pass = 0; pass < 2; pass++) {
      for (let i = 0; i < 32; i++) {
        const base = i * 4;
        expect(sc.getNodeByRangeIndex(base)).toBe(statements[i]);
        expect(sc.getNodeByRangeIndex(base + 1)).toBe(innerIds[i]);
        expect(sc.getNodeByRangeIndex(base + 2)).toBe(statements[i]);
        // Gap between statements falls back to enclosing Program.
        expect(sc.getNodeByRangeIndex(base + 3)).toBe(program);
      }
    }
  });

  test('picks the first matching child in forward visitorKeys and non-monotonic array order', () => {
    // BinaryExpression visitorKeys order is ['left', 'right']. When ranges
    // overlap at index 6, ESLint 10.14.0's `Traverser.traverse` calls
    // `this.break()` upon leaving `left` (`node === result`), returning `left`
    // without ever visiting `right`.
    const left = mkSpanNode('Identifier', 0, 10, { name: 'left' });
    const right = mkSpanNode('Identifier', 5, 15, { name: 'right' });
    const bin = mkSpanNode('BinaryExpression', 0, 15, {
      operator: '+',
      left,
      right,
    });
    // ArrayExpression with >= 16 elements and overlapping spans triggers linear
    // fallback and must also pick the first containing element.
    const elements: Array<ESTreeNode | null> = [null];
    const firstOverlap = mkSpanNode('Literal', 24, 28, { value: 'first' });
    const secondOverlap = mkSpanNode('Literal', 24, 28, { value: 'second' });
    elements.push(firstOverlap, secondOverlap);
    for (let i = 0; i < 16; i++) {
      elements.push(
        mkSpanNode('Literal', 30 + i * 2, 31 + i * 2, { value: i }),
      );
    }
    const arr = mkSpanNode('ArrayExpression', 19, 70, { elements });
    const program = mkSpanNode('Program', 0, 70, { body: [bin, arr] });

    const sc = createSourceCode({
      text: 'x'.repeat(70),
      ast: program,
      scopeManagerFactory: () => ({}),
    });

    expect(sc.getNodeByRangeIndex(6)).toBe(left);
    expect(sc.getNodeByRangeIndex(12)).toBe(right);
    expect(sc.getNodeByRangeIndex(25)).toBe(firstOverlap);
  });

  test('returns Property.key for shorthand destructuring with default (`const {foo = 0} = source;`)', () => {
    const text = 'const {foo = 0} = source;';
    // Offsets: `const ` [0..6], `{foo = 0}` [6..15], `foo` [7..10], `0` [13..14], `source` [18..24]
    const key = mkSpanNode('Identifier', 7, 10, { name: 'foo' });
    const valLeft = mkSpanNode('Identifier', 7, 10, { name: 'foo' });
    const valRight = mkSpanNode('Literal', 13, 14, { value: 0, raw: '0' });
    const assignPattern = mkSpanNode('AssignmentPattern', 7, 14, {
      left: valLeft,
      right: valRight,
    });
    valLeft.parent = assignPattern;
    valRight.parent = assignPattern;

    const prop = mkSpanNode('Property', 7, 14, {
      kind: 'init',
      method: false,
      shorthand: true,
      computed: false,
      key,
      value: assignPattern,
    });
    key.parent = prop;
    assignPattern.parent = prop;

    const objPattern = mkSpanNode('ObjectPattern', 6, 15, {
      properties: [prop],
    });
    prop.parent = objPattern;

    const initId = mkSpanNode('Identifier', 18, 24, { name: 'source' });
    const declarator = mkSpanNode('VariableDeclarator', 6, 24, {
      id: objPattern,
      init: initId,
    });
    objPattern.parent = declarator;
    initId.parent = declarator;

    const decl = mkSpanNode('VariableDeclaration', 0, 25, {
      kind: 'const',
      declarations: [declarator],
    });
    declarator.parent = decl;

    const program = mkSpanNode('Program', 0, 25, {
      sourceType: 'module',
      body: [decl],
    });
    decl.parent = program;

    const sc = createSourceCode({
      text,
      ast: program,
      scopeManagerFactory: () => ({}),
    });

    // At `foo` [7..10), ESLint 10.14.0 stops upon leaving `Property.key` (parent: Property),
    // never overwriting with `Property.value.left` (parent: AssignmentPattern).
    for (const offset of [7, 8, 9]) {
      const hit = sc.getNodeByRangeIndex(offset);
      expect(hit).toBe(key);
      expect(hit?.parent).toBe(prop);
      expect(hit?.parent?.type).toBe('Property');
    }
    // Offsets in ` = 0` outside `key` still advance to `Property.value`.
    expect(sc.getNodeByRangeIndex(11)).toBe(assignPattern);
    expect(sc.getNodeByRangeIndex(13)).toBe(valRight);
    expect(sc.getNodeByRangeIndex(18)).toBe(initId);
  });
});

describe('SourceCode lazy comments, backward cursors, padded slices, and scope caches', () => {
  // Source: `a + b * c - d;`
  // Tokens:
  //   0: `a` [0, 1]     1: `+` [2, 3]     2: `b` [4, 5]     3: `*` [6, 7]
  //   4: `c` [8, 9]     5: `-` [10, 11]   6: `d` [12, 13]   7: `;` [13, 14]
  // Comment: `/*mid*/` placed in a second fixture.
  function makeInstrumentedSC() {
    const text = 'a + /*c1*/ b * /*c2*/ c - d;';
    // Token offsets in `text`:
    //   0: `a` [0,1]   1: `+` [2,3]   (/*c1*/ [4,10])   2: `b` [11,12]
    //   3: `*` [13,14] (/*c2*/ [15,21]) 4: `c` [22,23]  5: `-` [24,25]
    //   6: `d` [26,27] 7: `;` [27,28]
    const starts = new Uint32Array([0, 2, 11, 13, 22, 24, 26, 27]);
    const ends = new Uint32Array([1, 3, 12, 14, 23, 25, 27, 28]);
    // Codes: 0 = Identifier, 2 = Punctuator
    const types = new Uint8Array([0, 2, 0, 2, 0, 2, 0, 2]);

    let commentReads = 0;
    const rawComments = [
      { type: 'Block' as const, value: 'c1', start: 4, end: 10 },
      { type: 'Block' as const, value: 'c2', start: 15, end: 21 },
    ];
    const parsedComments = rawComments.map((c) => {
      const entry = { ...c };
      Object.defineProperty(entry, 'value', {
        enumerable: true,
        get() {
          commentReads++;
          return c.value;
        },
      });
      return entry;
    });

    const sc = createSourceCode({
      text,
      ast: mkSpanNode('Program', 0, text.length),
      scopeManagerFactory: () => ({}),
      parsedTokens: { types, starts, ends },
      parsedComments,
    });
    return { sc, getCommentReads: () => commentReads };
  }

  test('pure token queries and padded slices do not materialize comments', () => {
    const { sc, getCommentReads } = makeInstrumentedSC();
    const left = mkSpanNode('Identifier', 0, 1); // `a`
    const mid = mkSpanNode('Identifier', 11, 12); // `b`
    const right = mkSpanNode('Identifier', 26, 27); // `d`

    expect(sc.getFirstToken(mid)?.value).toBe('b');
    expect(sc.getTokenBefore(mid)?.value).toBe('+');
    expect(sc.getTokenAfter(mid)?.value).toBe('*');
    expect(sc.getLastTokenBetween(left, right)?.value).toBe('-');
    expect(sc.getLastTokenBetween(left, right, 1)?.value).toBe('c');
    expect(sc.getLastTokensBetween(left, right, 3).map((t) => t.value)).toEqual(
      ['*', 'c', '-'],
    );
    // Padded slices use sparse token columns without materializing comments
    // and share token object identity with singular queries.
    const padded = sc.getTokens(mid, 1, 1);
    expect(padded.map((t) => t.value)).toEqual(['+', 'b', '*']);
    expect(padded[1]).toBe(sc.getFirstToken(mid));
    expect(sc.getTokensBetween(left, mid, 1).map((t) => t.value)).toEqual([
      'a',
      '+',
      'b',
    ]);
    expect(getCommentReads()).toBe(0);

    // Explicitly requesting comments now materializes them and interleaves accurately.
    expect(
      sc
        .getLastTokensBetween(left, right, { count: 3, includeComments: true })
        .map((t) => t.value),
    ).toEqual(['c2', 'c', '-']);
    expect(getCommentReads()).toBe(2);
  });

  test('getLastTokenBetween and getLastTokensBetween walk backward with early exit', () => {
    const { sc } = makeInstrumentedSC();
    const left = mkSpanNode('Identifier', 0, 1); // `a`
    const right = mkSpanNode('Identifier', 26, 27); // `d`
    // Gap tokens between `a` and `d`: `+`, `b`, `*`, `c`, `-`

    const visitedByLast: string[] = [];
    const found = sc.getLastTokenBetween(left, right, {
      skip: 1,
      filter: (t) => {
        visitedByLast.push(t.value);
        return t.type === 'Identifier';
      },
    });
    expect(found?.value).toBe('b');
    // Walks backward (`-`, `c` [match 0], `*`, `b` [match 1 -> stop!]); `+` is never visited.
    expect(visitedByLast).toEqual(['-', 'c', '*', 'b']);

    const visitedByLastMany: string[] = [];
    const lastTwo = sc.getLastTokensBetween(left, right, {
      count: 2,
      filter: (t) => {
        visitedByLastMany.push(t.value);
        return t.type === 'Punctuator';
      },
    });
    // Returned in forward source order (`*`, `-`), filtered in backward order (`-`, `c`, `*`), stopping before `b` and `+`.
    expect(lastTwo.map((t) => t.value)).toEqual(['*', '-']);
    expect(visitedByLastMany).toEqual(['-', 'c', '*']);

    // Zero count and inverted ranges short-circuit cleanly.
    expect(sc.getLastTokensBetween(left, right, 0)).toEqual([]);
    expect(sc.getLastTokenBetween(right, left)).toBeNull();
    expect(sc.getLastTokensBetween(right, left, 2)).toEqual([]);
  });

  test('getAncestors, getScope cache, markVariableAsUsed fast set, and isGlobalReference WeakSet', () => {
    const leaf = mkSpanNode('Identifier', 10, 13, { name: ' URL ' });
    leaf.name = 'URL';
    const propKey = mkSpanNode('Identifier', 15, 18, { name: 'URL' });
    const stmt = mkSpanNode('ExpressionStatement', 10, 19, {
      expression: leaf,
    });
    const program = mkSpanNode('Program', 0, 20, { body: [stmt] });
    stmt.parent = program;
    leaf.parent = stmt;
    propKey.parent = stmt;

    let acquireCalls = 0;
    let refReads = 0;
    const globalVar = {
      name: 'URL',
      defs: [] as unknown[],
      eslintUsed: false,
      references: [
        {
          get identifier() {
            refReads++;
            return leaf;
          },
        },
      ],
    };
    const localVar = { name: 'localHelper', defs: [{}], eslintUsed: false };
    const globalScope = {
      type: 'global',
      set: new Map<string, unknown>([['URL', globalVar]]),
      variables: [globalVar],
      upper: null,
    };
    const moduleScope = {
      type: 'module',
      set: new Map<string, unknown>([['localHelper', localVar]]),
      // Deliberately empty `variables` array to prove `scope.set.get(name)` fast path is used.
      variables: [] as Array<{ name: string; eslintUsed?: boolean }>,
      upper: globalScope,
    };

    const sc = createSourceCode({
      text: 'x'.repeat(20),
      ast: program,
      scopeManagerFactory: () => ({
        scopes: [globalScope, moduleScope],
        globalScope,
        acquire(n: ESTreeNode, inner?: boolean) {
          acquireCalls++;
          if (n === program) return inner ? moduleScope : globalScope;
          return undefined;
        },
      }),
    });

    expect(sc.getAncestors(leaf)).toEqual([program, stmt]);
    expect(sc.getAncestors(program)).toEqual([]);
    // @ts-expect-error testing runtime TypeError on missing node
    expect(() => sc.getAncestors(undefined)).toThrow(TypeError);

    // getScope caches per node in a WeakMap.
    expect(sc.getScope(leaf)).toBe(moduleScope);
    const firstAcquireCount = acquireCalls;
    expect(firstAcquireCount).toBeGreaterThan(0);
    expect(sc.getScope(leaf)).toBe(moduleScope);
    expect(acquireCalls).toBe(firstAcquireCount);

    // markVariableAsUsed resolves via `scope.set.get(name)` in O(1).
    expect(sc.markVariableAsUsed('localHelper', leaf)).toBe(true);
    expect(localVar.eslintUsed).toBe(true);
    expect(sc.markVariableAsUsed('missing', leaf)).toBe(false);

    // isGlobalReference indexes `variable.references` into a WeakSet once
    // and incrementally indexes newly appended references without re-reading earlier ones.
    expect(sc.isGlobalReference(leaf)).toBe(true);
    expect(sc.isGlobalReference(propKey)).toBe(false);
    expect(sc.isGlobalReference(leaf)).toBe(true);
    expect(refReads).toBe(1);

    const dynamicLeaf = mkSpanNode('Identifier', 0, 3, { name: 'URL' });
    globalVar.references.push({
      get identifier() {
        refReads++;
        return dynamicLeaf;
      },
    });
    expect(sc.isGlobalReference(dynamicLeaf)).toBe(true);
    expect(refReads).toBe(2);
  });

  test('isGlobalReference observes value references resolved later by scopeManager.addGlobals', () => {
    // `type Settings = Record<string, number>; Record();`
    const text = 'type Settings = Record<string, number>; Record();';
    const settingsId = mkSpanNode('Identifier', 5, 13, { name: 'Settings' });
    const typeRecordId = mkSpanNode('Identifier', 16, 22, { name: 'Record' });
    const strKw = mkSpanNode('TSStringKeyword', 23, 29);
    const numKw = mkSpanNode('TSNumberKeyword', 31, 37);
    const typeParams = mkSpanNode('TSTypeParameterInstantiation', 22, 38, {
      params: [strKw, numKw],
    });
    strKw.parent = typeParams;
    numKw.parent = typeParams;

    const typeRef = mkSpanNode('TSTypeReference', 16, 38, {
      typeName: typeRecordId,
      typeArguments: typeParams,
    });
    typeRecordId.parent = typeRef;
    typeParams.parent = typeRef;

    const typeAlias = mkSpanNode('TSTypeAliasDeclaration', 0, 39, {
      id: settingsId,
      typeAnnotation: typeRef,
      declare: false,
    });
    settingsId.parent = typeAlias;
    typeRef.parent = typeAlias;

    const callRecordId = mkSpanNode('Identifier', 40, 46, { name: 'Record' });
    const callExpr = mkSpanNode('CallExpression', 40, 48, {
      callee: callRecordId,
      arguments: [],
      optional: false,
    });
    callRecordId.parent = callExpr;

    const callStmt = mkSpanNode('ExpressionStatement', 40, 49, {
      expression: callExpr,
    });
    callExpr.parent = callStmt;

    const program = mkSpanNode('Program', 0, text.length, {
      sourceType: 'module',
      body: [typeAlias, callStmt],
    });
    typeAlias.parent = program;
    callStmt.parent = program;

    const sc = createSourceCode({
      text,
      ast: program,
      scopeManagerFactory: makeScopeManagerFactory(program, {
        filePath: 'settings.ts',
        useTsScope: true,
      }),
    });

    // 1. Type reference to TS lib `Record` resolves immediately and primes the cache.
    expect(sc.isGlobalReference(typeRecordId)).toBe(true);
    // 2. Dynamically registering `Record` as a value global appends `callRecordId`
    //    onto the same global Variable's `references` array.
    (sc.scopeManager as { addGlobals: (names: string[]) => void }).addGlobals([
      'Record',
    ]);
    expect(sc.isGlobalReference(callRecordId)).toBe(true);
  });

  test('numeric token padding with NaN/float/negative/Infinity matches across cold and materialized streams', () => {
    const text = 'a + b;';
    const makeSimpleSC = () => {
      const aNode = mkSpanNode('Identifier', 0, 1, { name: 'a' });
      const bNode = mkSpanNode('Identifier', 4, 5, { name: 'b' });
      const bin = mkSpanNode('BinaryExpression', 0, 5, {
        operator: '+',
        left: aNode,
        right: bNode,
      });
      aNode.parent = bin;
      bNode.parent = bin;
      const stmt = mkSpanNode('ExpressionStatement', 0, 6, { expression: bin });
      bin.parent = stmt;
      const ast = mkSpanNode('Program', 0, 6, {
        sourceType: 'module',
        body: [stmt],
      });
      stmt.parent = ast;
      const sc = createSourceCode({
        text,
        ast,
        scopeManagerFactory: () => ({}),
        parsedTokens: {
          types: new Uint8Array([0, 2, 0, 2]),
          starts: new Uint32Array([0, 2, 4, 5]),
          ends: new Uint32Array([1, 3, 5, 6]),
        },
        parsedComments: [],
      });
      return { sc, aNode, bNode };
    };

    const runSuite = (materializeFirst: boolean) => {
      const { sc, aNode, bNode } = makeSimpleSC();
      if (materializeFirst) {
        expect(sc.tokensAndComments.map((t) => t.value)).toEqual([
          'a',
          '+',
          'b',
          ';',
        ]);
      }
      return {
        astNaN: sc.getTokens(sc.ast, Number.NaN).map((t) => t.value),
        astNaNBoth: sc
          .getTokens(sc.ast, Number.NaN, Number.NaN)
          .map((t) => t.value),
        bBefore1AfterNaN: sc
          .getTokens(bNode, 1, Number.NaN)
          .map((t) => t.value),
        aUndefAfter1: sc.getTokens(aNode, undefined, 1).map((t) => t.value),
        aFloat: sc.getTokens(aNode, 1.9, 1.9).map((t) => t.value),
        shrinkNeg1: sc.getTokens(sc.ast, -1, -1).map((t) => t.value),
        bInfinity: sc
          .getTokens(bNode, Number.POSITIVE_INFINITY, Number.POSITIVE_INFINITY)
          .map((t) => t.value),
        betweenNaN: sc
          .getTokensBetween(aNode, bNode, Number.NaN)
          .map((t) => t.value),
        betweenNeg1: sc.getTokensBetween(aNode, bNode, -1).map((t) => t.value),
        firstTokensNaN: sc
          .getFirstTokens(sc.ast, Number.NaN)
          .map((t) => t.value),
        firstTokensFloat: sc.getFirstTokens(sc.ast, 1.9).map((t) => t.value),
        firstTokenNaN: sc.getFirstToken(sc.ast, Number.NaN)?.value,
        firstTokenFloat: sc.getFirstToken(sc.ast, 1.9)?.value,
      };
    };

    const expected = {
      astNaN: ['a', '+', 'b', ';'],
      astNaNBoth: ['a', '+', 'b', ';'],
      bBefore1AfterNaN: ['+', 'b'],
      aUndefAfter1: ['a', '+'],
      aFloat: ['a', '+'],
      shrinkNeg1: ['+', 'b'],
      bInfinity: ['b'],
      betweenNaN: ['+'],
      betweenNeg1: [],
      firstTokensNaN: [],
      firstTokensFloat: ['a'],
      firstTokenNaN: 'a',
      firstTokenFloat: '+',
    };

    // Cold sparse token stream and materialized array stream must behave identically.
    expect(runSuite(false)).toEqual(expected);
    expect(runSuite(true)).toEqual(expected);
  });

  test('negative trailing padding mirrors ESLint Array.prototype.slice negative end indices on cold and materialized streams', () => {
    // Source: ` /*c*/ a;`
    // Comment: `/*c*/` [1, 6]; Tokens: `a` [7, 8], `;` [8, 9] (length = 2).
    // For `id` (`a`, firstIdx = 0, lastIdx = 0):
    //   after =  0 -> slice(0,  1) -> ['a']
    //   after = -1 -> slice(0,  0) -> []
    //   after = -2 -> slice(0, -1) -> ['a'] (counts backward from len = 2!)
    //   after = -3 -> slice(0, -2) -> []
    // For leading 0-token comment span [1, 6] (firstIdx = 0, lastIdx = -1):
    //   after =  0 -> slice(0,  0) -> []
    //   after = -1 -> slice(0, -1) -> ['a']
    //   after = -2 -> slice(0, -2) -> []
    const text = ' /*c*/ a;';
    const makeShortSC = () => {
      const id = mkSpanNode('Identifier', 7, 8, { name: 'a' });
      const stmt = mkSpanNode('ExpressionStatement', 7, 9, { expression: id });
      id.parent = stmt;
      const ast = mkSpanNode('Program', 0, text.length, {
        sourceType: 'module',
        body: [stmt],
      });
      stmt.parent = ast;
      const leadingZeroTokenSpan = mkSpanNode('Block', 1, 6);
      const sc = createSourceCode({
        text,
        ast,
        scopeManagerFactory: () => ({}),
        parsedTokens: {
          types: new Uint8Array([0, 2]),
          starts: new Uint32Array([7, 8]),
          ends: new Uint32Array([8, 9]),
        },
        parsedComments: [{ type: 'Block', value: 'c', start: 1, end: 6 }],
      });
      return { sc, id, leadingZeroTokenSpan };
    };

    const runNegativeEndSuite = (materializeFirst: boolean) => {
      const { sc, id, leadingZeroTokenSpan } = makeShortSC();
      if (materializeFirst) {
        expect(sc.tokensAndComments.map((t) => t.value)).toEqual([
          'c',
          'a',
          ';',
        ]);
      }
      return {
        idAfter0: sc.getTokens(id, 0, 0).map((t) => t.value),
        idAfterNeg1: sc.getTokens(id, 0, -1).map((t) => t.value),
        idAfterNeg2: sc.getTokens(id, 0, -2).map((t) => t.value),
        idAfterNeg3: sc.getTokens(id, 0, -3).map((t) => t.value),
        idAfterNeg4: sc.getTokens(id, 0, -4).map((t) => t.value),
        zeroAfter0: sc
          .getTokens(leadingZeroTokenSpan, 0, 0)
          .map((t) => t.value),
        zeroAfterNeg1: sc
          .getTokens(leadingZeroTokenSpan, 0, -1)
          .map((t) => t.value),
        zeroAfterNeg2: sc
          .getTokens(leadingZeroTokenSpan, 0, -2)
          .map((t) => t.value),
      };
    };

    const expected = {
      idAfter0: ['a'],
      idAfterNeg1: [],
      idAfterNeg2: ['a'],
      idAfterNeg3: [],
      idAfterNeg4: [],
      zeroAfter0: [],
      zeroAfterNeg1: ['a'],
      zeroAfterNeg2: [],
    };

    expect(runNegativeEndSuite(false)).toEqual(expected);
    expect(runNegativeEndSuite(true)).toEqual(expected);
  });

  test('reuses caller-provided lineStarts and LineCursor across comments, directives, and partial-cache token materialization', () => {
    // Exercise LF, CRLF, CR, LS, PS terminators plus a leading shebang omitted
    // from parsedComments and an inline disable directive.
    const text =
      '#!/usr/bin/env node\n// c1\r\nconst a = 1;\r/* eslint-disable-next-line no-console */\u2028let b = 2;\u2029// c2';
    const precomputed = buildLineStartOffsets(text);
    const idAStart = text.indexOf('a = 1');
    const idBStart = text.indexOf('b = 2');
    const c1Start = text.indexOf('// c1');
    const dirStart = text.indexOf('/* eslint-disable');
    const dirEnd = text.indexOf('*/', dirStart) + 2;
    const c2Start = text.indexOf('// c2');

    const parsedTokens = {
      types: new Uint8Array([1, 0, 2, 4, 2, 1, 0, 2, 4, 2]),
      starts: new Uint32Array([
        text.indexOf('const'),
        idAStart,
        idAStart + 2,
        idAStart + 4,
        idAStart + 5,
        text.indexOf('let'),
        idBStart,
        idBStart + 2,
        idBStart + 4,
        idBStart + 5,
      ]),
      ends: new Uint32Array([
        text.indexOf('const') + 5,
        idAStart + 1,
        idAStart + 3,
        idAStart + 5,
        idAStart + 6,
        text.indexOf('let') + 3,
        idBStart + 1,
        idBStart + 3,
        idBStart + 5,
        idBStart + 6,
      ]),
    };
    const parsedComments = [
      { type: 'Line' as const, value: ' c1', start: c1Start, end: c1Start + 5 },
      {
        type: 'Block' as const,
        value: ' eslint-disable-next-line no-console ',
        start: dirStart,
        end: dirEnd,
      },
      { type: 'Line' as const, value: ' c2', start: c2Start, end: text.length },
    ];

    const make = (withLineStarts: boolean) => {
      const ast = mkSpanNode('Program', 0, text.length, {
        sourceType: 'module',
        body: [],
      });
      return createSourceCode({
        text,
        ast,
        scopeManagerFactory: () => ({}),
        lineStarts: withLineStarts ? precomputed : undefined,
        parsedTokens,
        parsedComments,
      });
    };

    const withReuse = make(true);
    const withoutReuse = make(false);

    // Populate _tokenCache sparsely first so ensureTokens takes the _tokenCache
    // + LineCursor completion path, then materialize the full token array.
    const firstTok = withReuse.getFirstToken(withReuse.ast);
    const lastTok = withReuse.getLastToken(withReuse.ast);
    expect(firstTok?.value).toBe('const');
    expect(lastTok?.value).toBe(';');

    const allWithReuse = withReuse.getTokens(withReuse.ast);
    const allWithoutReuse = withoutReuse.getTokens(withoutReuse.ast);
    expect(allWithReuse).toEqual(allWithoutReuse);
    // Previously-cached sparse token instances are preserved by identity.
    expect(allWithReuse[0]).toBe(firstTok);
    expect(allWithReuse[allWithReuse.length - 1]).toBe(lastTok);

    // Comments (including synthesized leading shebang) and directives match bit-for-bit.
    expect(withReuse.getAllComments()).toEqual(withoutReuse.getAllComments());
    expect(withReuse.getDisableDirectives()).toEqual(
      withoutReuse.getDisableDirectives(),
    );
    expect(withReuse.getLocFromIndex(c2Start)).toEqual(
      withoutReuse.getLocFromIndex(c2Start),
    );

    // Compact Uint32Array `parsedCommentData` matches `parsedComments` across
    // lazy comment materialization, directives, commentsExistBetween, and isSpaceBetween.
    const commentData = new Uint32Array([
      0,
      c1Start,
      c1Start + 5,
      1,
      dirStart,
      dirEnd,
      0,
      c2Start,
      text.length,
    ]);
    const fromData = createSourceCode({
      text,
      ast: mkSpanNode('Program', 0, text.length, {
        sourceType: 'module',
        body: [],
      }),
      scopeManagerFactory: () => ({}),
      lineStarts: precomputed,
      parsedTokens,
      parsedCommentData: commentData,
    });
    const aTok = mkSpanNode('Identifier', idAStart, idAStart + 1);
    const bTok = mkSpanNode('Identifier', idBStart, idBStart + 1);
    // Query raw-data fast paths before materializing Comment[] objects.
    expect(fromData.commentsExistBetween(aTok, bTok)).toBe(true);
    expect(fromData.commentsExistBetween(aTok, bTok)).toBe(
      withReuse.commentsExistBetween(aTok, bTok),
    );
    expect(fromData.isSpaceBetween(aTok, bTok)).toBe(
      withReuse.isSpaceBetween(aTok, bTok),
    );
    expect(fromData.getDisableDirectives()).toEqual(
      withReuse.getDisableDirectives(),
    );
    expect(fromData.getAllComments()).toEqual(withReuse.getAllComments());
    // Re-query after materialization to confirm identical behavior.
    expect(fromData.commentsExistBetween(aTok, bTok)).toBe(true);
    expect(fromData.isSpaceBetween(aTok, bTok)).toBe(
      withReuse.isSpaceBetween(aTok, bTok),
    );
  });

  test('class-based SourceCode shares prototype methods and own lazy descriptors across instances and isolates engine directive state privately', () => {
    const text1 =
      '/* global Foo:writable */\n/* eslint-disable-next-line no-console */\nFoo();';
    const text2 = 'const bar = 2;';
    let scope1Calls = 0;
    const scope1 = { type: 'global', variables: [] };
    const sc1 = createSourceCode({
      text: text1,
      ast: mkSpanNode('Program', 0, text1.length, { body: [] }),
      scopeManagerFactory: () => {
        scope1Calls++;
        return scope1;
      },
      parsedComments: [
        { type: 'Block', value: ' global Foo:writable ', start: 0, end: 25 },
        {
          type: 'Block',
          value: ' eslint-disable-next-line no-console ',
          start: 26,
          end: 65,
        },
      ],
    });
    const sc2 = createSourceCode({
      text: text2,
      ast: mkSpanNode('Program', 0, text2.length, { body: [] }),
      scopeManagerFactory: () => ({}),
    });

    // Prototype methods are shared across instances (no per-file closures).
    expect(Object.getPrototypeOf(sc1)).toBe(Object.getPrototypeOf(sc2));
    expect(Object.getPrototypeOf(sc1)).not.toBe(Object.prototype);
    expect(sc1.getText).toBe(sc2.getText);
    expect(sc1.getFirstToken).toBe(sc2.getFirstToken);
    expect(sc1.getScope).toBe(sc2.getScope);
    expect(Object.hasOwn(sc1, 'getText')).toBe(false);

    // ESLint v10 exposes `lines`, `scopeManager`, and `tokensAndComments` as
    // own enumerable properties so shallow copies (`{ ...sourceCode }`) retain
    // them; rslint shares one module-level getter function per field and keeps
    // them lazy until accessed.
    expect(scope1Calls).toBe(0);
    for (const key of ['lines', 'scopeManager', 'tokensAndComments'] as const) {
      const desc1 = Object.getOwnPropertyDescriptor(sc1, key);
      const desc2 = Object.getOwnPropertyDescriptor(sc2, key);
      expect(desc1?.enumerable, key).toBe(true);
      expect(desc1?.configurable, key).toBe(true);
      expect(typeof desc1?.get, key).toBe('function');
      expect(desc1?.get, key).toBe(desc2?.get);
    }
    expect(scope1Calls).toBe(0);
    expect(Object.keys(sc1).sort()).toEqual([
      'ast',
      'hasBOM',
      'isESTree',
      'lines',
      'parserServices',
      'scopeManager',
      'text',
      'tokensAndComments',
      'visitorKeys',
    ]);
    expect(Object.getOwnPropertyNames(sc1).sort()).toEqual([
      'ast',
      'hasBOM',
      'isESTree',
      'lines',
      'parserServices',
      'scopeManager',
      'text',
      'tokensAndComments',
      'visitorKeys',
    ]);
    expect(scope1Calls).toBe(0);
    expect(Object.getOwnPropertySymbols(Object.getPrototypeOf(sc1))).toEqual(
      [],
    );

    // Shallow object spread retains all public ESLint own fields while keeping
    // the private Symbol state non-enumerable.
    const spreadCopy = { ...sc1 };
    expect(scope1Calls).toBe(1);
    expect(spreadCopy.text).toBe(text1);
    expect(spreadCopy.ast).toBe(sc1.ast);
    expect(spreadCopy.hasBOM).toBe(false);
    expect(spreadCopy.isESTree).toBe(true);
    expect(spreadCopy.visitorKeys).toBe(sc1.visitorKeys);
    expect(spreadCopy.parserServices).toBe(sc1.parserServices);
    expect(spreadCopy.lines).toEqual([
      '/* global Foo:writable */',
      '/* eslint-disable-next-line no-console */',
      'Foo();',
    ]);
    expect(spreadCopy.scopeManager).toBe(scope1);
    expect(spreadCopy.tokensAndComments.map((t) => t.value)).toEqual([
      ' global Foo:writable ',
      ' eslint-disable-next-line no-console ',
    ]);
    expect(Object.getOwnPropertySymbols(spreadCopy)).toEqual([]);

    // Mutating public getAllComments() output cannot corrupt private engine directives/scope.
    const publicComments = sc1.getAllComments();
    publicComments[0].value = ' tampered ';
    publicComments[1].value = ' tampered ';
    expect(getEngineDisableDirectives(sc1)).toHaveLength(1);
    expect(getEngineInlineScopeConfig(sc1).inlineGlobals?.Foo?.value).toBe(
      'writable',
    );
    // Foreign non-SourceCodeImpl objects safely return empty engine state.
    expect(getEngineDisableDirectives({} as typeof sc1)).toEqual([]);
    expect(getEngineInlineScopeConfig({} as typeof sc1)).toEqual({});
  });

  test('SourceCode works transparently through Object.create, frozen Object.create, and Proxy wrappers (compat shims)', () => {
    const text =
      '/* header */\n/* eslint-disable-next-line no-console */\nconst x = 1;';
    const id = mkSpanNode(
      'Identifier',
      text.indexOf('x'),
      text.indexOf('x') + 1,
      {
        name: 'x',
      },
    );
    const lit = mkSpanNode(
      'Literal',
      text.indexOf('1'),
      text.indexOf('1') + 1,
      {
        value: 1,
      },
    );
    const program = mkSpanNode('Program', 0, text.length, { body: [id, lit] });
    id.parent = program;
    lit.parent = program;
    const globalScope = { type: 'global', set: new Map(), variables: [] };
    const sc = createSourceCode({
      text,
      ast: program,
      scopeManagerFactory: () => ({
        scopes: [globalScope],
        globalScope,
        acquire: () => globalScope,
      }),
      parsedTokens: {
        types: new Uint8Array([1, 0, 2, 4, 2]),
        starts: new Uint32Array([
          text.indexOf('const'),
          text.indexOf('x'),
          text.indexOf('='),
          text.indexOf('1'),
          text.indexOf(';'),
        ]),
        ends: new Uint32Array([
          text.indexOf('const') + 5,
          text.indexOf('x') + 1,
          text.indexOf('=') + 1,
          text.indexOf('1') + 1,
          text.indexOf(';') + 1,
        ]),
      },
      parsedComments: [
        { type: 'Block', value: ' header ', start: 0, end: 12 },
        {
          type: 'Block',
          value: ' eslint-disable-next-line no-console ',
          start: 13,
          end: 52,
        },
      ],
    });

    const wrappers: Array<readonly [string, typeof sc]> = [
      ['Object.create', Object.create(sc) as typeof sc],
      ['frozen Object.create', Object.freeze(Object.create(sc)) as typeof sc],
      ['plain Proxy', new Proxy(sc, {})],
      [
        '@eslint/compat-style Proxy',
        new Proxy(sc, {
          get(target, prop, receiver) {
            if (prop === 'legacyShim') return () => 'shimmed';
            return Reflect.get(target, prop, receiver);
          },
        }),
      ],
    ];

    for (const [label, wrapped] of wrappers) {
      expect(wrapped.text, label).toBe(text);
      expect(wrapped.ast, label).toBe(program);
      expect(wrapped.lines, label).toEqual([
        '/* header */',
        '/* eslint-disable-next-line no-console */',
        'const x = 1;',
      ]);
      expect(wrapped.getText(id), label).toBe('x');
      expect(
        wrapped.getAllComments().map((c) => c.value),
        label,
      ).toEqual([' header ', ' eslint-disable-next-line no-console ']);
      expect(wrapped.getTokenAfter(id)?.value, label).toBe('=');
      expect(wrapped.getLastToken(program)?.value, label).toBe(';');
      expect(
        wrapped.getTokens(id, 1, 1).map((t) => t.value),
        label,
      ).toEqual(['const', 'x', '=']);
      expect(wrapped.getScope(id), label).toBe(globalScope);
      expect(wrapped.tokensAndComments.length, label).toBe(7);
      expect(getEngineDisableDirectives(wrapped), label).toHaveLength(1);
    }
  });
});
