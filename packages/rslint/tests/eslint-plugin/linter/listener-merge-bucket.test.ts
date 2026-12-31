/**
 * Anchor-type extraction + bucketed dispatch tests for listener-merge.
 *
 * Two layers of coverage:
 *
 *   1. `extractAnchorTypes` unit tests — verify the static analysis of
 *      an esquery selector AST against every grammar shape in ESLint
 *      v10's `lib/linter/esquery.js::analyzeSelector`. Each test takes
 *      a raw selector string, parses it via the `esquery` package, and
 *      asserts the anchor-type set the function returns. A `null` return
 *      means "wildcard — could match any node type"; an array means "only
 *      these node types can match".
 *
 *   2. `mergeListeners` integration tests — verify the bucketed dispatch
 *      table the visitor consumes. For each selector class we check
 *      both that the right `esqueryByType.enter` bucket is populated AND
 *      that wildcards land in `enterWildcard`. These tests double as the
 *      regression net for the visitor's `fireEnter` per-type lookup.
 *
 * Why both: the unit tests pin the algorithm's case set; the integration
 * tests pin the runtime data structure shape. A bug in either path
 * (helper mis-classifying a case, or `bucketByAnchor` mis-filing the
 * result) would be caught by one of the two.
 */

import { describe, test, expect } from 'rstack/test';
import { createRequire } from 'node:module';

import {
  extractAnchorTypes,
  mergeListeners,
  visit,
} from '../../../src/eslint-plugin/linter/listener-merge.js';
import {
  VISITOR_KEYS,
  getVisitorKeys,
} from '../../../src/languages/js/visitor-keys.js';
import type { ESTreeNode } from '../../../src/languages/js/types.js';

const require = createRequire(import.meta.url);
const esquery = require('esquery') as {
  parse: (s: string) => object;
  matches: (
    node: object,
    selector: object,
    ancestry: readonly object[],
    options?: object,
  ) => boolean;
};

test('reports each distinct selector failure once per owner and visit', () => {
  const ast = {
    type: 'Program',
    body: ['a', 'a', 'b', 'ok'].map((name) => ({
      type: 'ExpressionStatement',
      expression: { type: 'Identifier', name },
    })),
  } as unknown as ESTreeNode;
  const selector =
    'Identifier[name="ok"], Identifier[name="a"]:bad-a, Identifier[name="b"]:bad-b';
  let matches = 0;
  const merged = mergeListeners([
    { ruleName: 'first-owner', listeners: { [selector]: () => matches++ } },
    {
      ruleName: 'other-owner',
      listeners: { [selector]: [() => {}, () => {}] },
    },
    {
      ruleName: 'throws',
      listeners: {
        Identifier() {
          throw new Error('listener failure');
        },
      },
    },
  ]);

  const visitFile = () => {
    const errors: Array<[string | undefined, string]> = [];
    visit(ast, merged, {
      onListenerError: ({ ruleName, err }) =>
        errors.push([
          ruleName,
          err instanceof Error ? err.message : String(err),
        ]),
    });
    return errors.sort();
  };
  const expected = [
    ['first-owner', 'Unknown class name: bad-a'],
    ['first-owner', 'Unknown class name: bad-b'],
    ['other-owner', 'Unknown class name: bad-a'],
    ['other-owner', 'Unknown class name: bad-b'],
    ...Array.from({ length: 4 }, () => ['throws', 'listener failure']),
  ];
  expect(visitFile()).toEqual(expected);
  expect(visitFile()).toEqual(expected);
  expect(matches).toBe(2);
});

test('nested visits preserve outer ancestry for later enter and exit selectors', () => {
  const outer = {
    type: 'Program',
    body: [
      {
        type: 'FunctionDeclaration',
        id: { type: 'Identifier', name: 'outer' },
        params: [],
        body: {
          type: 'BlockStatement',
          body: [
            {
              type: 'ExpressionStatement',
              expression: { type: 'Identifier', name: 'outerRef' },
            },
          ],
        },
      },
    ],
  } as unknown as ESTreeNode;
  const inner = {
    type: 'BlockStatement',
    body: [
      {
        type: 'ExpressionStatement',
        expression: { type: 'Identifier', name: 'innerRef' },
      },
    ],
  } as unknown as ESTreeNode;
  const events: string[] = [];
  const innerListeners = mergeListeners([
    {
      listeners: {
        'BlockStatement > ExpressionStatement > Identifier'() {
          events.push('inner-enter');
        },
        'BlockStatement > ExpressionStatement > Identifier:exit'() {
          events.push('inner-exit');
        },
      },
    },
  ]);
  const nested = (phase: string, node: ESTreeNode): void => {
    if (node.name !== 'outerRef') return;
    events.push(phase);
    expect(visit(inner, innerListeners).visitedNodes).toBe(3);
  };
  const outerListeners = mergeListeners([
    {
      listeners: {
        Identifier: (node) => nested('outer-bare-enter', node),
        'Identifier:exit': (node) => nested('outer-bare-exit', node),
        'FunctionDeclaration > BlockStatement > ExpressionStatement > Identifier'() {
          events.push('outer-enter');
        },
        'FunctionDeclaration > BlockStatement > ExpressionStatement > Identifier:exit'() {
          events.push('outer-exit');
        },
      },
    },
  ]);
  expect(visit(outer, outerListeners)).toEqual({
    cancelled: false,
    visitedNodes: 6,
  });
  expect(events).toEqual([
    'outer-bare-enter',
    'inner-enter',
    'inner-exit',
    'outer-enter',
    'outer-bare-exit',
    'inner-enter',
    'inner-exit',
    'outer-exit',
  ]);
});

test('selector attribute getters can nest a visit without changing outer ancestry', () => {
  const inner = {
    type: 'Program',
    body: [
      {
        type: 'ExpressionStatement',
        expression: { type: 'Identifier', name: 'inner' },
      },
    ],
  } as unknown as ESTreeNode;
  let nestedMatches = 0;
  const innerListeners = mergeListeners([
    {
      listeners: {
        'Program > ExpressionStatement > Identifier[name="inner"]'() {
          nestedMatches++;
        },
      },
    },
  ]);
  const outer = {
    type: 'Program',
    body: [
      {
        type: 'ExpressionStatement',
        expression: {
          type: 'Identifier',
          get name() {
            visit(inner, innerListeners);
            return 'outer';
          },
        },
      },
    ],
  } as unknown as ESTreeNode;
  const events: string[] = [];
  const outerListeners = mergeListeners([
    {
      listeners: {
        'Program > ExpressionStatement > Identifier[name="outer"]'() {
          events.push('enter');
        },
        'Program > ExpressionStatement > Identifier[name="outer"]:exit'() {
          events.push('exit');
        },
      },
    },
  ]);
  expect(visit(outer, outerListeners).visitedNodes).toBe(3);
  expect(events).toEqual(['enter', 'exit']);
  expect(nestedMatches).toBeGreaterThanOrEqual(2);
});

/**
 * Helper: parse a selector via esquery and run the anchor extractor on it.
 * Throws if the selector is unparseable so tests fail loudly rather than
 * silently treating bad input as wildcard.
 */
function anchorsOf(selector: string): readonly string[] | null {
  const ast = esquery.parse(selector) as Parameters<
    typeof extractAnchorTypes
  >[0];
  return extractAnchorTypes(ast);
}

/**
 * Helper: build a MergedListeners from a single rule's listener map and
 * return the post-bucket dispatch table for assertions.
 */
function mergeAndGetBuckets(listeners: Record<string, () => void>) {
  return mergeListeners([{ ruleName: 'test', listeners }]).esqueryByType;
}

function compiledSelectorFor(raw: string): object {
  const merged = mergeListeners([
    { ruleName: 'cache-probe', listeners: { [raw]: () => {} } },
  ]);
  const entry = merged.esqueryByType.enter
    .get('Identifier')
    ?.find((candidate) => candidate.raw === raw);
  if (entry?.selector == null) {
    throw new Error(`expected a compiled Identifier selector for ${raw}`);
  }
  return entry.selector;
}

function cacheProbeProgram(): ESTreeNode {
  return {
    type: 'Program',
    sourceType: 'module',
    body: [
      {
        type: 'ExpressionStatement',
        expression: { type: 'Identifier', name: 'first' },
      },
      {
        type: 'ExpressionStatement',
        expression: {
          type: 'CallExpression',
          callee: { type: 'Identifier', name: 'target' },
          arguments: [],
          optional: false,
        },
      },
    ],
  } as unknown as ESTreeNode;
}

// ─────────────────────────────────────────────────────────────────────
// extractAnchorTypes — unit
// ─────────────────────────────────────────────────────────────────────

describe('extractAnchorTypes — esquery grammar coverage', () => {
  test('bare identifier → single anchor', () => {
    expect(anchorsOf('Identifier')).toEqual(['Identifier']);
    expect(anchorsOf('TSEnumDeclaration')).toEqual(['TSEnumDeclaration']);
  });

  test('wildcard `*` → null (wildcard bucket)', () => {
    expect(anchorsOf('*')).toBeNull();
  });

  test('child combinator `A > B` → right side', () => {
    expect(anchorsOf('Program > FunctionDeclaration')).toEqual([
      'FunctionDeclaration',
    ]);
    // Right side is the matched node, not the parent — `Program` itself
    // is just the qualifier and should NOT appear in the anchor set.
    expect(anchorsOf('Program > FunctionDeclaration')).not.toContain('Program');
  });

  test('descendant combinator `A B` → right side', () => {
    expect(anchorsOf('FunctionDeclaration ReturnStatement')).toEqual([
      'ReturnStatement',
    ]);
  });

  test('adjacent sibling `A + B` → right side', () => {
    expect(anchorsOf('VariableDeclaration + ExpressionStatement')).toEqual([
      'ExpressionStatement',
    ]);
  });

  test('general sibling `A ~ B` → right side', () => {
    expect(anchorsOf('ImportDeclaration ~ ExportDeclaration')).toEqual([
      'ExportDeclaration',
    ]);
  });

  test(':matches(A, B) → union of all sub-anchors', () => {
    const anchors = anchorsOf(
      ':matches(TSInterfaceDeclaration, TSTypeAliasDeclaration)',
    );
    expect(new Set(anchors)).toEqual(
      new Set(['TSInterfaceDeclaration', 'TSTypeAliasDeclaration']),
    );
  });

  test(':matches with any wildcard sub → null', () => {
    // If even one branch of `:matches` is wildcard-typed, the whole
    // selector becomes wildcard (the union with "anything" is "anything").
    expect(anchorsOf(':matches(Identifier, *)')).toBeNull();
  });

  test(':not(B) standalone → null (negation matches any type)', () => {
    expect(anchorsOf(':not(FunctionDeclaration)')).toBeNull();
  });

  test('compound A:has(B) → anchor narrows to A', () => {
    // `:has` itself is wildcard, but the compound with `A` constrains
    // matching to only nodes of type A. Same as `A` alone for anchor
    // extraction purposes.
    expect(anchorsOf('FunctionDeclaration:has(ReturnStatement)')).toEqual([
      'FunctionDeclaration',
    ]);
  });

  test('compound A:not(B) → anchor narrows to A', () => {
    expect(anchorsOf('Identifier:not([name="self"])')).toEqual(['Identifier']);
  });

  test('compound with attribute filter → anchor narrows to type', () => {
    expect(anchorsOf('BinaryExpression[operator="+"]')).toEqual([
      'BinaryExpression',
    ]);
  });

  test('compound with multiple typed components → intersection', () => {
    // Pathological but valid: `A B` is not compound, but `A.label` and
    // similar use compound. For a literal compound of two types, the
    // intersection of their anchor sets is what matches both — typically
    // empty in practice, but the algorithm must compute it correctly.
    // `:matches(A, B):matches(B, C)` → intersection({A,B}, {B,C}) = {B}.
    expect(anchorsOf(':matches(A, B):matches(B, C)')).toEqual(['B']);
  });

  test(':function pseudo-class → 3 function-bearing types', () => {
    // ESLint v10's special-case: `:function` matches any function-form
    // node. Without this, rules using `:function` would silently fail
    // since esquery treats it as an unrecognized class otherwise.
    expect(new Set(anchorsOf(':function'))).toEqual(
      new Set([
        'FunctionDeclaration',
        'FunctionExpression',
        'ArrowFunctionExpression',
      ]),
    );
  });

  test('other pseudo-classes → null (wildcard)', () => {
    // Any `:xxx` pseudo-class that isn't `:function` falls through to
    // null so the selector is treated as wildcard — same as ESLint v10.
    expect(anchorsOf(':statement')).toBeNull();
  });

  test('attribute-only selector → null (wildcard)', () => {
    // `[name="foo"]` alone has no type identifier, so it could match
    // any node with the right attribute.
    expect(anchorsOf('[name="foo"]')).toBeNull();
  });

  test('nth-child pseudo → null', () => {
    // Structural pseudo without a type identifier → wildcard.
    expect(anchorsOf(':nth-child(2)')).toBeNull();
  });

  test('nested combinator `A > B > C` → deepest right side', () => {
    expect(anchorsOf('Program > BlockStatement > ReturnStatement')).toEqual([
      'ReturnStatement',
    ]);
  });

  test('nested matches in child `Program > :matches(A, B)` → union', () => {
    const anchors = anchorsOf(
      'Program > :matches(ClassDeclaration, TSEnumDeclaration)',
    );
    expect(new Set(anchors)).toEqual(
      new Set(['ClassDeclaration', 'TSEnumDeclaration']),
    );
  });
});

// ─────────────────────────────────────────────────────────────────────
// mergeListeners — bucketed dispatch table
// ─────────────────────────────────────────────────────────────────────

describe('mergeListeners — esqueryByType bucket assembly', () => {
  test('simple selector files into the by-type bucket as an isSimple entry', () => {
    // ESLint v10 unifies bare-type and esquery selectors into one
    // NodeEventGenerator dispatch so they specificity-sort against
    // each other. The runner mirrors this: `Identifier` produces a
    // by-type bucket entry with `isSimple: true` (no `esquery.matches`
    // is called at dispatch time — the bucket key already filtered to
    // matching nodes). Pre-fix bare-type selectors lived in a separate
    // `simple` map and always ran BEFORE every esquery selector,
    // inverting cross-rule observation order vs ESLint.
    const buckets = mergeAndGetBuckets({ Identifier: () => {} });
    const entries = buckets.enter.get('Identifier') ?? [];
    expect(entries).toHaveLength(1);
    expect(entries[0].raw).toBe('Identifier');
    expect(entries[0].isSimple).toBe(true);
    expect(entries[0].selector).toBeNull();
    expect(entries[0].attributeCount).toBe(0);
    expect(entries[0].identifierCount).toBe(1);
    expect(buckets.enterWildcard).toEqual([]);
  });

  test('child-combinator selector files under right-side type', () => {
    const buckets = mergeAndGetBuckets({
      'Program > FunctionDeclaration': () => {},
    });
    expect(buckets.enter.get('FunctionDeclaration')?.length).toBe(1);
    // Crucially, `Program` is NOT in the bucket — selector only fires
    // when the visitor reaches a FunctionDeclaration node.
    expect(buckets.enter.has('Program')).toBe(false);
    expect(buckets.enterWildcard).toEqual([]);
  });

  test(':matches(A, B) files under both A and B', () => {
    const buckets = mergeAndGetBuckets({
      ':matches(ClassDeclaration, FunctionDeclaration)': () => {},
    });
    expect(buckets.enter.get('ClassDeclaration')?.length).toBe(1);
    expect(buckets.enter.get('FunctionDeclaration')?.length).toBe(1);
    expect(buckets.enterWildcard).toEqual([]);
  });

  test(':not(B) standalone goes to wildcard', () => {
    const buckets = mergeAndGetBuckets({
      ':not(FunctionDeclaration)': () => {},
    });
    expect(buckets.enter.size).toBe(0);
    expect(buckets.enterWildcard.length).toBe(1);
  });

  test('A:not(B) compound narrows to A', () => {
    const buckets = mergeAndGetBuckets({
      'Identifier:not([name="self"])': () => {},
    });
    expect(buckets.enter.get('Identifier')?.length).toBe(1);
    expect(buckets.enterWildcard).toEqual([]);
  });

  test('attribute-only selector goes to wildcard', () => {
    const buckets = mergeAndGetBuckets({ '[name="foo"]': () => {} });
    expect(buckets.enter.size).toBe(0);
    expect(buckets.enterWildcard.length).toBe(1);
  });

  test(':exit selectors land in the exit bucket, not enter', () => {
    const buckets = mergeAndGetBuckets({
      'Program > FunctionDeclaration:exit': () => {},
    });
    expect(buckets.enter.size).toBe(0);
    expect(buckets.exit.get('FunctionDeclaration')?.length).toBe(1);
    expect(buckets.enterWildcard).toEqual([]);
    expect(buckets.exitWildcard).toEqual([]);
  });

  test('multiple selectors targeting the same anchor share one bucket entry list', () => {
    const buckets = mergeAndGetBuckets({
      'Program > FunctionDeclaration': () => {},
      'Module > FunctionDeclaration': () => {},
    });
    // Both file under FunctionDeclaration — the bucket has 2 entries.
    expect(buckets.enter.get('FunctionDeclaration')?.length).toBe(2);
    // No other anchor types pulled in.
    expect(buckets.enter.size).toBe(1);
  });

  test(':function pseudo-class fans out to all 3 function types', () => {
    const buckets = mergeAndGetBuckets({ ':function': () => {} });
    // Each of the 3 function types has its own bucket entry pointing
    // at the same listener.
    expect(buckets.enter.get('FunctionDeclaration')?.length).toBe(1);
    expect(buckets.enter.get('FunctionExpression')?.length).toBe(1);
    expect(buckets.enter.get('ArrowFunctionExpression')?.length).toBe(1);
    expect(buckets.enterWildcard).toEqual([]);
  });
});

// ─────────────────────────────────────────────────────────────────────
// worker-local selector compilation cache
// ─────────────────────────────────────────────────────────────────────

describe('mergeListeners — selector compilation cache', () => {
  test('reuses only immutable metadata; listeners and regexp state remain per merge', () => {
    const raw = 'Identifier[name=/^target$/i]';
    let firstHits = 0;
    const first = mergeListeners([
      {
        ruleName: 'first-rule',
        listeners: { [raw]: () => firstHits++ },
      },
    ]);
    const firstEntry = first.esqueryByType.enter.get('Identifier')?.[0];
    expect(firstEntry).toBeDefined();

    visit(cacheProbeProgram(), first);
    expect(firstHits).toBe(1);

    let secondHits = 0;
    const second = mergeListeners([
      {
        ruleName: 'second-rule',
        listeners: { [raw]: () => secondHits++ },
      },
    ]);
    const secondEntry = second.esqueryByType.enter.get('Identifier')?.[0];
    expect(secondEntry).toBeDefined();

    // The cache publishes only compilation metadata. Each merge still owns a
    // fresh entry/listener array with the current rule attribution.
    expect(secondEntry).not.toBe(firstEntry);
    expect(secondEntry?.listeners).not.toBe(firstEntry?.listeners);
    expect(secondEntry?.listeners.map((listener) => listener.ruleName)).toEqual(
      ['second-rule'],
    );
    expect(secondEntry?.selector).toBe(firstEntry?.selector);
    expect(secondEntry?.anchorTypes).toBe(firstEntry?.anchorTypes);
    expect(Object.isFrozen(secondEntry?.selector)).toBe(true);
    expect(Object.isFrozen(secondEntry?.anchorTypes)).toBe(true);

    const parsed = secondEntry?.selector as {
      selectors: Array<{
        value?: { value?: RegExp };
      }>;
    };
    const regexp = parsed.selectors[1]?.value?.value;
    expect(regexp).toBeInstanceOf(RegExp);
    expect(Object.isFrozen(regexp)).toBe(true);
    expect(regexp?.lastIndex).toBe(0);

    // Reusing the cached RegExp-bearing parse tree on later files neither
    // calls the first file's closure nor carries matcher state forward.
    visit(cacheProbeProgram(), second);
    visit(cacheProbeProgram(), second);
    expect(firstHits).toBe(1);
    expect(secondHits).toBe(2);
    expect(regexp?.lastIndex).toBe(0);
  });

  test('keys by exact raw selector spelling', () => {
    const doubleQuoted = 'Identifier[name="target"]';
    const singleQuoted = "Identifier[name='target']";
    const first = compiledSelectorFor(doubleQuoted);
    expect(compiledSelectorFor(doubleQuoted)).toBe(first);
    expect(compiledSelectorFor(singleQuoted)).not.toBe(first);
  });

  test('cached invalid message is attributed to the current rule on every merge', () => {
    const raw = 'Foo > ';
    const first = mergeListeners([
      {
        ruleName: 'first-bad-rule',
        listeners: { [raw]: [() => {}, () => {}] },
      },
    ]);
    const second = mergeListeners([
      { ruleName: 'second-bad-rule', listeners: { [raw]: () => {} } },
      { ruleName: 'third-bad-rule', listeners: { [raw]: () => {} } },
    ]);

    expect(first.selectorErrors).toHaveLength(1);
    expect(second.selectorErrors).toHaveLength(2);
    expect(first.selectorErrors[0].ruleName).toBe('first-bad-rule');
    expect(second.selectorErrors.map((error) => error.ruleName)).toEqual([
      'second-bad-rule',
      'third-bad-rule',
    ]);
    expect(second.selectorErrors[0].message).toBe(
      first.selectorErrors[0].message,
    );
  });

  test('preserves canonical esquery behavior after metadata reuse', () => {
    const expected: Record<string, number> = {
      Identifier: 2,
      'Identifier:exit': 2,
      'Program > ExpressionStatement': 2,
      'Program Identifier': 2,
      'ExpressionStatement + ExpressionStatement': 1,
      'ExpressionStatement ~ ExpressionStatement': 1,
      'Identifier[name="target"]': 1,
      'CallExpression > Identifier.callee': 1,
      ':statement': 2,
      'Identifier:not([name="first"])': 1,
      ':matches(Identifier, CallExpression)': 3,
      'CallExpression:has(Identifier[name="target"])': 1,
      'Program > :nth-child(2)': 1,
      '*[name="target"]': 1,
    };

    const run = (): Record<string, number> => {
      const counts: Record<string, number> = {};
      const listeners: Record<string, () => void> = {};
      for (const raw of Object.keys(expected)) {
        listeners[raw] = () => {
          counts[raw] = (counts[raw] ?? 0) + 1;
        };
      }
      visit(
        cacheProbeProgram(),
        mergeListeners([{ ruleName: 'grammar-probe', listeners }]),
      );
      return counts;
    };

    expect(run()).toEqual(expected);
    // A second merge exercises the cached parse/specificity/anchor metadata
    // with a fresh listener set and a fresh file AST.
    expect(run()).toEqual(expected);
  });

  test('is bounded to 2048 FIFO entries and bare selectors never enter it', () => {
    const raw = (index: number) =>
      `Identifier[name="__rslint_selector_cache_${index}"]`;
    let first!: object;
    let third!: object;

    // Whatever earlier tests left in this worker is displaced before this
    // loop finishes. The resulting cache contains exactly these 2048 new raw
    // selectors in insertion order.
    for (let index = 0; index < 2048; index++) {
      const selector = compiledSelectorFor(raw(index));
      if (index === 0) first = selector;
      if (index === 2) third = selector;
    }

    // Capacity is at least 2048, and a hit does not promote the oldest entry.
    expect(compiledSelectorFor(raw(0))).toBe(first);
    compiledSelectorFor(raw(2048));
    // The 2049th insertion evicted raw(0), proving the exact bound and FIFO
    // rather than LRU behavior.
    expect(compiledSelectorFor(raw(0))).not.toBe(first);

    // After reinserting raw(0), raw(2) is oldest. If either bare enter/exit
    // selector touched the compilation cache it would evict raw(2).
    mergeListeners([
      {
        ruleName: 'bare-probe',
        listeners: { CacheProbe: () => {}, 'CacheProbe:exit': () => {} },
      },
    ]);
    expect(compiledSelectorFor(raw(2))).toBe(third);
  });
});

// ─────────────────────────────────────────────────────────────────────
// visit() no-ESQuery fast path
// ─────────────────────────────────────────────────────────────────────

describe('visit — no-ESQuery fast path', () => {
  // Synthetic AST: Program { body: [ExpressionStatement { expression: Identifier "x" }] }
  // We use a literal object tree because visit() only looks at `type` and
  // visitor-key children; we don't need a real parse.
  // Synthetic nodes — we deliberately omit `range`/`loc` because visit()
  // does not read them; only `type` + visitor-key children matter. Cast
  // through `unknown` to satisfy the stricter ESTreeNode interface used
  // by visit's signature without forcing a real parse.
  const x = { type: 'Identifier', name: 'x', start: 0, end: 1 };
  const expr = {
    type: 'ExpressionStatement',
    expression: x,
    start: 0,
    end: 2,
  };
  const program = {
    type: 'Program',
    body: [expr],
    start: 0,
    end: 2,
  } as unknown as ESTreeNode;

  test('simple-only listeners still fire on matching nodes', () => {
    // Post-M4: bare-type listeners file into `esqueryByType.enter` as
    // `isSimple: true` entries — `fireEnter` skips `esquery.matches`
    // for them (the bucket key already filtered to matching node
    // types), so dispatch cost is the same as the pre-refactor
    // separate `simple` map but ordering is unified with esquery.
    const seen: string[] = [];
    const merged = mergeListeners([
      {
        ruleName: 'test',
        listeners: {
          Program: () => seen.push('Program'),
          Identifier: () => seen.push('Identifier'),
        },
      },
    ]);
    // Bare-type entries land in the by-type bucket (one per type).
    expect(merged.esqueryByType.enter.size).toBe(2);
    expect(merged.esqueryByType.enter.get('Program')?.[0].isSimple).toBe(true);
    expect(merged.esqueryByType.enter.get('Identifier')?.[0].isSimple).toBe(
      true,
    );
    expect(merged.esqueryByType.enterWildcard.length).toBe(0);
    const result = visit(program, merged);
    expect(result.cancelled).toBe(false);
    expect(seen).toEqual(['Program', 'Identifier']);
  });

  test('esquery selector still resolves ancestor combinators when registered', () => {
    // Sanity: when an esquery selector IS present, the non-fast-path
    // branch runs and ancestry is maintained — the `Program > Identifier`
    // child combinator must still fire on the descendant Identifier.
    const seen: string[] = [];
    const merged = mergeListeners([
      {
        ruleName: 'test',
        listeners: {
          // Child combinator: requires ancestry to evaluate correctly.
          // Identifier is two levels deep so this should NOT fire
          // (Program > ExpressionStatement > Identifier is the structure).
          'Program > Identifier': () => seen.push('direct-child-of-program'),
          'Program Identifier': () => seen.push('descendant-of-program'),
        },
      },
    ]);
    expect(merged.esqueryByType.enter.size).toBeGreaterThan(0);
    visit(program, merged);
    // The Identifier is NOT a direct child of Program (it's nested under
    // ExpressionStatement.expression), so `>` should not fire — but the
    // descendant combinator should. This proves ancestry is being
    // maintained correctly in the non-fast-path.
    expect(seen).toEqual(['descendant-of-program']);
  });

  test('mixed simple + esquery: ancestry maintained, simple fires too', () => {
    const seen: string[] = [];
    const merged = mergeListeners([
      {
        ruleName: 'test',
        listeners: {
          Program: () => seen.push('Program'),
          'Program > ExpressionStatement': () => seen.push('direct-expr-stmt'),
        },
      },
    ]);
    expect(merged.esqueryByType.enter.size).toBeGreaterThan(0);
    visit(program, merged);
    expect(seen).toContain('Program');
    expect(seen).toContain('direct-expr-stmt');
  });
});

// ─────────────────────────────────────────────────────────────────────
// ESQUERY_OPTIONS on TypeScript / JSX ASTs + alwaysMatches / usesAncestry
// ─────────────────────────────────────────────────────────────────────

function linkParents(root: ESTreeNode): ESTreeNode {
  const walk = (node: ESTreeNode, parent: ESTreeNode | null = null): void => {
    node.parent = parent;
    const keys = VISITOR_KEYS[node.type] ?? getVisitorKeys(node);
    for (const k of keys) {
      const v = node[k];
      if (Array.isArray(v)) {
        for (const item of v) {
          if (item && typeof item === 'object' && (item as ESTreeNode).type) {
            walk(item as ESTreeNode, node);
          }
        }
      } else if (v && typeof v === 'object' && (v as ESTreeNode).type) {
        walk(v as ESTreeNode, node);
      }
    }
  };
  walk(root);
  return root;
}

describe('ESQUERY_OPTIONS, alwaysMatches, and usesAncestry classification', () => {
  test(':has(...) and sibling selectors on parent-linked TypeScript/JSX ASTs never leak along .parent', () => {
    // `Component` contains a `TSTypeAnnotation` and `JSXElement` with `.parent`
    // back-pointers, while a sibling statement later in `Program.body` contains
    // `Identifier[name="outside"]`. Without `ESQUERY_OPTIONS`, esquery's
    // estraverse fallback (`Object.keys`) walks `TSTypeAnnotation.parent` back
    // up to `Program` and either infinite-recurses or falsely matches `outside`.
    const ast = linkParents({
      type: 'Program',
      sourceType: 'module',
      body: [
        {
          type: 'FunctionDeclaration',
          id: { type: 'Identifier', name: 'Component' },
          params: [
            {
              type: 'Identifier',
              name: 'props',
              typeAnnotation: {
                type: 'TSTypeAnnotation',
                typeAnnotation: {
                  type: 'TSTypeReference',
                  typeName: { type: 'Identifier', name: 'Props' },
                },
              },
            },
          ],
          body: {
            type: 'BlockStatement',
            body: [
              {
                type: 'ReturnStatement',
                argument: {
                  type: 'JSXElement',
                  openingElement: {
                    type: 'JSXOpeningElement',
                    name: { type: 'JSXIdentifier', name: 'Badge' },
                    attributes: [],
                    selfClosing: true,
                  },
                  closingElement: null,
                  children: [],
                },
              },
            ],
          },
        },
        {
          type: 'ExpressionStatement',
          expression: { type: 'Identifier', name: 'outside' },
        },
      ],
    } as unknown as ESTreeNode);

    const hits: Record<string, number> = {};
    const count = (key: string) => () => {
      hits[key] = (hits[key] ?? 0) + 1;
    };
    const merged = mergeListeners([
      {
        ruleName: 'ts-jsx-esquery',
        listeners: {
          'FunctionDeclaration:has(Identifier[name="Props"])':
            count('hasProps'),
          'FunctionDeclaration:has(Identifier[name="outside"])':
            count('hasOutside'),
          'FunctionDeclaration:has(JSXIdentifier[name="Badge"])':
            count('hasBadge'),
          'JSXElement:has(Identifier)': count('jsxHasId'),
        },
      },
    ]);

    expect(visit(ast, merged).cancelled).toBe(false);
    expect(hits).toEqual({
      hasProps: 1,
      hasBadge: 1,
    });
  });

  test('classifies alwaysMatches vs non-ancestry vs ancestry-using selectors accurately', () => {
    const ast = linkParents({
      type: 'Program',
      sourceType: 'module',
      body: [
        {
          type: 'FunctionDeclaration',
          id: { type: 'Identifier', name: 'fn' },
          async: true,
          params: [],
          body: {
            type: 'BlockStatement',
            body: [
              {
                type: 'ExpressionStatement',
                expression: {
                  type: 'CallExpression',
                  optional: false,
                  callee: { type: 'Identifier', name: 'run' },
                  arguments: [
                    {
                      type: 'MetaProperty',
                      meta: { type: 'Identifier', name: 'new' },
                      property: { type: 'Identifier', name: 'target' },
                    },
                  ],
                },
              },
              {
                type: 'ReturnStatement',
                argument: null,
              },
            ],
          },
        },
      ],
    } as unknown as ESTreeNode);

    const alwaysMatchSelectors = [
      'Identifier',
      '*',
      ':function',
      ':matches(Identifier, CallExpression, :function)',
    ];
    const nonAncestrySelectors = [
      ':statement',
      ':declaration',
      'CallExpression[callee.name="run"]',
      'Identifier:not([name="run"])',
      'FunctionDeclaration:has(MetaProperty)',
    ];
    const ancestrySelectors = [
      ':expression',
      ':pattern',
      'CallExpression > .callee',
      'FunctionDeclaration CallExpression',
      'Program > FunctionDeclaration',
      'ExpressionStatement + ReturnStatement',
      'ExpressionStatement ~ ReturnStatement',
    ];

    const hits: Record<string, number> = {};
    const all = [
      ...alwaysMatchSelectors,
      ...nonAncestrySelectors,
      ...ancestrySelectors,
    ];
    const merged = mergeListeners([
      {
        ruleName: 'classification',
        listeners: Object.fromEntries(
          all.map((s) => [
            s,
            () => {
              hits[s] = (hits[s] ?? 0) + 1;
            },
          ]),
        ),
      },
    ]);

    const byRaw = new Map(merged.esqueryList.enter.map((e) => [e.raw, e]));
    for (const s of alwaysMatchSelectors) {
      expect(byRaw.get(s)?.alwaysMatches).toBe(true);
      expect(byRaw.get(s)?.usesAncestry).toBe(false);
    }
    for (const s of nonAncestrySelectors) {
      expect(byRaw.get(s)?.alwaysMatches).toBe(false);
      expect(byRaw.get(s)?.usesAncestry).toBe(false);
    }
    for (const s of ancestrySelectors) {
      expect(byRaw.get(s)?.alwaysMatches).toBe(false);
      expect(byRaw.get(s)?.usesAncestry).toBe(true);
    }

    // Non-ancestry merge (`alwaysMatches` + attribute / `:not` / `:has` / `:statement`)
    // runs cleanly with `needsAncestry === false` (`EMPTY_ANCESTRY`).
    const nonAncestryHits: Record<string, number> = {};
    const nonAncestryMerged = mergeListeners([
      {
        ruleName: 'no-ancestry',
        listeners: Object.fromEntries(
          [...alwaysMatchSelectors, ...nonAncestrySelectors].map((s) => [
            s,
            () => {
              nonAncestryHits[s] = (nonAncestryHits[s] ?? 0) + 1;
            },
          ]),
        ),
      },
    ]);
    expect(visit(ast, nonAncestryMerged).visitedNodes).toBe(11);
    expect(nonAncestryHits).toEqual({
      Identifier: 4,
      '*': 11,
      ':function': 1,
      ':matches(Identifier, CallExpression, :function)': 6,
      ':statement': 4,
      ':declaration': 1,
      'CallExpression[callee.name="run"]': 1,
      'Identifier:not([name="run"])': 3,
      'FunctionDeclaration:has(MetaProperty)': 1,
    });

    visit(ast, merged);
    expect(hits).toEqual({
      Identifier: 4, // fn, run, new, target
      '*': 11,
      ':function': 1,
      ':matches(Identifier, CallExpression, :function)': 6,
      ':statement': 4, // FunctionDeclaration, BlockStatement, ExpressionStatement, ReturnStatement
      ':declaration': 1,
      'CallExpression[callee.name="run"]': 1,
      'Identifier:not([name="run"])': 3,
      'FunctionDeclaration:has(MetaProperty)': 1,
      // `new` and `target` under `MetaProperty` are excluded by `:expression` / `:pattern`.
      ':expression': 4, // CallExpression, run, MetaProperty, fn
      ':pattern': 4,
      'CallExpression > .callee': 1,
      'FunctionDeclaration CallExpression': 1,
      'Program > FunctionDeclaration': 1,
      'ExpressionStatement + ReturnStatement': 1,
      'ExpressionStatement ~ ReturnStatement': 1,
    });
  });

  test('standalone :expression and :pattern exclude import.meta Identifiers without other ancestry selectors', () => {
    const importMetaAst = linkParents({
      type: 'Program',
      sourceType: 'module',
      body: [
        {
          type: 'ExpressionStatement',
          expression: {
            type: 'MetaProperty',
            meta: { type: 'Identifier', name: 'import' },
            property: { type: 'Identifier', name: 'meta' },
          },
        },
      ],
    } as unknown as ESTreeNode);

    // Register ONLY `:expression` (and separately `:Pattern` case-insensitively)
    // so `needsAncestry` depends solely on `selectorUsesAncestry` for `class`.
    const exprMatchedTypes: string[] = [];
    const exprMerged = mergeListeners([
      {
        ruleName: 'only-expression',
        listeners: {
          ':expression': (n) => exprMatchedTypes.push(n.type),
        },
      },
    ]);
    visit(importMetaAst, exprMerged);
    expect(exprMatchedTypes).toEqual(['MetaProperty']);

    const patternMatchedTypes: string[] = [];
    const patternMerged = mergeListeners([
      {
        ruleName: 'only-pattern-upper',
        listeners: {
          ':Pattern': (n) => patternMatchedTypes.push(n.type),
        },
      },
    ]);
    visit(importMetaAst, patternMerged);
    expect(patternMatchedTypes).toEqual(['MetaProperty']);
  });

  test('zero-copy :has(...) supports nested :has, leading combinators, :exit, RegExp, :expression on import.meta, and cache eviction', () => {
    const ast = linkParents({
      type: 'Program',
      sourceType: 'module',
      body: [
        {
          type: 'FunctionDeclaration',
          id: { type: 'Identifier', name: 'useCounter' },
          params: [],
          body: {
            type: 'BlockStatement',
            body: [
              {
                type: 'VariableDeclaration',
                kind: 'const',
                declarations: [
                  {
                    type: 'VariableDeclarator',
                    id: {
                      type: 'ArrayPattern',
                      elements: [
                        { type: 'Identifier', name: 'count' },
                        { type: 'Identifier', name: 'setCount' },
                      ],
                    },
                    init: {
                      type: 'CallExpression',
                      callee: { type: 'Identifier', name: 'useState' },
                      arguments: [{ type: 'Literal', value: 0 }],
                      optional: false,
                    },
                  },
                ],
              },
              {
                type: 'ExpressionStatement',
                expression: {
                  type: 'MetaProperty',
                  meta: { type: 'Identifier', name: 'import' },
                  property: { type: 'Identifier', name: 'meta' },
                },
              },
              {
                type: 'ReturnStatement',
                argument: { type: 'Identifier', name: 'count' },
              },
            ],
          },
        },
      ],
    } as unknown as ESTreeNode);

    const hits: Record<string, number> = {};
    const record = (k: string) => () => {
      hits[k] = (hits[k] ?? 0) + 1;
    };
    const errors: string[] = [];

    const hookSelector =
      'VariableDeclarator[init.type="CallExpression"]:has(ArrayPattern[elements.length=2][elements.0.type="Identifier"][elements.1.type="Identifier"])';

    const merged = mergeListeners([
      {
        ruleName: 'has-suite',
        listeners: {
          [hookSelector]: record('hook'),
          [`${hookSelector}:exit`]: record('hookExit'),
          // Nested :has inside :has
          'FunctionDeclaration:has(BlockStatement:has(ReturnStatement > Identifier[name=/^count$/]))':
            record('nestedHas'),
          // Leading child combinator inside :has (`exactNode` relies on empty root subAncestry)
          'VariableDeclarator:has(> ArrayPattern)': record('leadingChildHas'),
          'VariableDeclarator:has(> ArrayPattern:has(> Identifier[name="setCount"]))':
            record('nestedLeadingChildHas'),
          // Sibling combinator inside :has
          'BlockStatement:has(ExpressionStatement + ReturnStatement)':
            record('adjacentInHas'),
          // Built-in :expression inside :has must still exclude MetaProperty.meta / .property
          'MetaProperty:has(Identifier:expression)': record(
            'metaHasIdExpression',
          ),
          // Built-in :statement co-occurring with :has in the same selector
          ':statement:has(MetaProperty)': record('statementHasMeta'),
          // Unknown class co-occurring with :has (including Object.prototype keys like
          // `:constructor`) still reports `Unknown class name: ...`
          'ReturnStatement:has(Identifier):bad-has-class': record('badClass'),
          ':has(Identifier):constructor': record('badConstructorClass'),
        },
      },
    ]);

    // Specificity of outer selector ignores identifiers inside `:has(...)`, matching ESLint v10.
    const hookEntry = merged.esqueryByType.enter
      .get('VariableDeclarator')
      ?.find((e) => e.raw === hookSelector);
    expect(hookEntry?.identifierCount).toBe(1);
    expect(hookEntry?.attributeCount).toBe(1);

    // Count `Object.assign` calls during visit to verify zero VISITOR_KEYS table copies.
    const origAssign = Object.assign;
    let visitorKeysAssignCopies = 0;
    Object.assign = ((...args: Parameters<typeof Object.assign>) => {
      if ((args as unknown[]).includes(VISITOR_KEYS)) visitorKeysAssignCopies++;
      return origAssign(...args);
    }) as typeof Object.assign;
    try {
      visit(ast, merged, {
        onListenerError: ({ err }) => {
          errors.push(err instanceof Error ? err.message : String(err));
        },
      });
    } finally {
      Object.assign = origAssign;
    }

    expect(visitorKeysAssignCopies).toBe(0);
    expect(errors.sort()).toEqual([
      'Unknown class name: bad-has-class',
      'Unknown class name: constructor',
    ]);
    expect(hits).toEqual({
      hook: 1,
      hookExit: 1,
      nestedHas: 1,
      leadingChildHas: 1,
      nestedLeadingChildHas: 1,
      adjacentInHas: 1,
      // FunctionDeclaration, BlockStatement, and ExpressionStatement contain MetaProperty
      statementHasMeta: 3,
    });

    // Even if >2048 later selectors evict `hookSelector` from `selectorCompilationCache`,
    // an already-merged listener table retains its own `:has()` clauses cleanly.
    for (let i = 0; i < 2055; i++) {
      compiledSelectorFor(`Identifier[name="__rslint_has_evict_${i}"]`);
    }
    visit(ast, merged);
    expect(hits.hook).toBe(2);
    expect(hits.hookExit).toBe(2);
  });

  test('deeply freezes extracted :has(...) sub-selectors and RegExp values against cross-file mutation', () => {
    const raw = 'Program:has(Identifier[name=/^foo$/])';
    const nestedRaw =
      'Program:has(BlockStatement:has(Identifier[name=/^foo$/]))';

    const first = mergeListeners([
      {
        ruleName: 'first-file',
        listeners: {
          [raw]: () => {},
          [nestedRaw]: () => {},
        },
      },
    ]);

    const assertDeepFrozen = (value: unknown): void => {
      if (value == null || typeof value !== 'object') return;
      expect(Object.isFrozen(value)).toBe(true);
      for (const child of Object.values(value as Record<string, unknown>)) {
        assertDeepFrozen(child);
      }
    };

    const entries = first.esqueryByType.enter.get('Program') ?? [];
    expect(entries).toHaveLength(2);
    for (const entry of entries) {
      assertDeepFrozen(entry.selector);
      assertDeepFrozen(entry.hasClauses);
    }

    // Attempting to overwrite the cached RegExp inside `:has(...)` throws TypeError
    // and cannot corrupt subsequent merges on later files.
    const directEntry = entries.find((e) => e.raw === raw)!;
    const compound = directEntry.hasClauses[0].selectors[0] as {
      selectors: Array<{ value?: { value?: RegExp } }>;
    };
    const attrValue = compound.selectors[1].value!;
    expect(attrValue.value).toBeInstanceOf(RegExp);
    expect(Object.isFrozen(attrValue.value)).toBe(true);
    expect(() => {
      attrValue.value = /^bar$/;
    }).toThrow(TypeError);

    const fooProgram = {
      type: 'Program',
      sourceType: 'module',
      body: [
        {
          type: 'BlockStatement',
          body: [
            {
              type: 'ExpressionStatement',
              expression: { type: 'Identifier', name: 'foo' },
            },
          ],
        },
      ],
    } as unknown as ESTreeNode;

    let directMatches = 0;
    let nestedMatches = 0;
    const second = mergeListeners([
      {
        ruleName: 'second-file',
        listeners: {
          [raw]: () => directMatches++,
          [nestedRaw]: () => nestedMatches++,
        },
      },
    ]);
    visit(fooProgram, second);
    expect(directMatches).toBe(1);
    expect(nestedMatches).toBe(1);
  });
});

// ─────────────────────────────────────────────────────────────────────
// Differential tests: fast-path predicates vs canonical esquery.matches
// + amortized cancelFlag behavior
// ─────────────────────────────────────────────────────────────────────

describe('ESQuery fast-path predicates — differential parity with esquery.matches', () => {
  const ESQ_OPTS = { visitorKeys: VISITOR_KEYS, fallback: getVisitorKeys };

  // Rich synthetic AST exercising strings, booleans, numbers, null, undefined,
  // stringified bools/numbers ("true"/"0"/"null"), nested paths, custom
  // toString(), missing properties, and parent-child pairs.
  const customStrObj = { toString: () => 'customTarget' };
  const richAst = {
    type: 'Program',
    sourceType: 'module',
    body: [
      {
        type: 'ExpressionStatement',
        expression: {
          type: 'CallExpression',
          optional: false,
          callee: {
            type: 'MemberExpression',
            computed: false,
            object: { type: 'Identifier', name: 'console' },
            property: { type: 'Identifier', name: 'log' },
          },
          arguments: [
            { type: 'Literal', value: true, raw: 'true' },
            { type: 'Literal', value: false, raw: 'false' },
            { type: 'Literal', value: 'true', raw: '"true"' },
            { type: 'Literal', value: 0, raw: '0' },
            { type: 'Literal', value: -0, raw: '-0' },
            { type: 'Literal', value: '0', raw: '"0"' },
            { type: 'Literal', value: 42, raw: '42' },
            { type: 'Literal', value: null, raw: 'null' },
            { type: 'Literal', value: 'null', raw: '"null"' },
            { type: 'Literal', value: undefined, raw: 'undefined' },
            { type: 'Literal', value: 'undefined', raw: '"undefined"' },
            { type: 'Literal', value: '', raw: '""' },
            { type: 'Identifier', name: customStrObj },
          ],
        },
      },
      {
        type: 'ExpressionStatement',
        expression: {
          type: 'CallExpression',
          optional: true,
          callee: {
            type: 'MemberExpression',
            computed: true,
            object: null,
            property: { type: 'Identifier', name: 'prop' },
          },
          arguments: [],
        },
      },
      {
        type: 'VariableDeclaration',
        kind: 'const',
        declarations: [
          {
            type: 'VariableDeclarator',
            id: { type: 'Identifier', name: 'x' },
            init: {
              type: 'BinaryExpression',
              operator: '+',
              left: { type: 'Literal', value: 1 },
              right: { type: 'Literal', value: 2 },
            },
          },
        ],
      },
    ],
  } as unknown as ESTreeNode;

  // Collect every (node, reversedAncestry) visited by DFS for direct differential checks.
  function collectAllNodes(
    root: ESTreeNode,
  ): Array<{ id: number; node: ESTreeNode; revAncestry: ESTreeNode[] }> {
    const out: Array<{
      id: number;
      node: ESTreeNode;
      revAncestry: ESTreeNode[];
    }> = [];
    const stack: ESTreeNode[] = [];
    const walk = (n: ESTreeNode) => {
      out.push({ id: out.length, node: n, revAncestry: [...stack].reverse() });
      const keys = VISITOR_KEYS[n.type] ?? getVisitorKeys(n);
      stack.push(n);
      for (const k of keys) {
        const v = n[k];
        if (Array.isArray(v)) {
          for (const item of v) {
            if (item && typeof item === 'object' && (item as ESTreeNode).type) {
              walk(item as ESTreeNode);
            }
          }
        } else if (v && typeof v === 'object' && (v as ESTreeNode).type) {
          walk(v as ESTreeNode);
        }
      }
      stack.pop();
    };
    walk(root);
    return out;
  }

  const allNodes = collectAllNodes(richAst);
  const nodeIds = new WeakMap<ESTreeNode, number>(
    allNodes.map(({ id, node }) => [node, id]),
  );

  const fastSelectors = [
    'Identifier[name="console"]',
    'Identifier[name="customTarget"]',
    'Identifier[name!="console"]',
    'CallExpression[callee.object.name="console"]',
    'CallExpression[callee.object.name="null"]',
    'CallExpression[callee.object.name="undefined"]',
    'CallExpression[callee.computed=true]',
    'CallExpression[callee.computed=false]',
    'CallExpression[optional=true]',
    'CallExpression[optional=false]',
    'CallExpression[optional!=true]',
    'CallExpression[optional]',
    'CallExpression[callee.object]',
    'CallExpression[callee.object.name]',
    'CallExpression[arguments.length=0]',
    'Literal[value=true]',
    'Literal[value=false]',
    'Literal[value=0]',
    'Literal[value=42]',
    'Literal[value=null]',
    'Literal[value="undefined"]',
    'Literal[value=""]',
    'Literal[value]',
    'Literal[value!=null]',
    'VariableDeclaration[kind="const"]',
    'BinaryExpression[operator="+"][left.value=1]',
    '[optional=true]',
    '[callee.object.name="console"]',
    'MemberExpression > Identifier',
    'CallExpression > MemberExpression',
    'CallExpression[optional=false] > MemberExpression[computed=false]',
    'CallExpression[optional=true] > MemberExpression[computed=true]',
    'Program > ExpressionStatement',
    'Program > VariableDeclaration[kind="const"]',
    '* > Identifier[name="x"]',
    'ExpressionStatement > *',
    'program > ExpressionStatement',
    'BinaryExpression > Literal[value=1]',
  ];

  test('every fast-path selector compiles to fastMatch and matches exact same nodes as esquery.matches', () => {
    for (const sel of fastSelectors) {
      const parsed = esquery.parse(sel);
      const expectedIds = allNodes
        .filter(({ node, revAncestry }) =>
          esquery.matches(node, parsed, revAncestry, ESQ_OPTS),
        )
        .map(({ id }) => id);

      const actualIds: number[] = [];
      const merged = mergeListeners([
        {
          ruleName: 'diff-probe',
          listeners: {
            [sel]: (node) => {
              actualIds.push(nodeIds.get(node)!);
            },
          },
        },
      ]);
      const entry = merged.esqueryList.enter[0] as unknown as {
        fastMatch: unknown;
      };
      expect(entry.fastMatch, `expected fastMatch for ${sel}`).toBeTypeOf(
        'function',
      );
      visit(richAst, merged);
      expect(actualIds, `mismatch for selector: ${sel}`).toEqual(expectedIds);
    }
  });

  test('non-fast selectors fall back cleanly to esquery.matches (fastMatch === null)', () => {
    const fallbackSelectors = [
      'Program > ExpressionStatement > CallExpression',
      'Program Identifier',
      'ExpressionStatement + VariableDeclaration',
      'CallExpression > Identifier.callee',
      'Identifier[name=/^log$/]',
      'Literal[value>10]',
      'Identifier:not([name="x"])',
      ':statement',
      '!CallExpression > MemberExpression',
    ];
    for (const sel of fallbackSelectors) {
      const parsed = esquery.parse(sel);
      const expectedIds = allNodes
        .filter(({ node, revAncestry }) =>
          esquery.matches(node, parsed, revAncestry, ESQ_OPTS),
        )
        .map(({ id }) => id);
      const actualIds: number[] = [];
      const merged = mergeListeners([
        {
          ruleName: 'fallback-probe',
          listeners: {
            [sel]: (node) => {
              actualIds.push(nodeIds.get(node)!);
            },
          },
        },
      ]);
      const entry = merged.esqueryList.enter[0] as unknown as {
        fastMatch: unknown;
      };
      expect(entry.fastMatch, `expected fallback for ${sel}`).toBeNull();
      visit(richAst, merged);
      expect(actualIds, `mismatch for fallback selector: ${sel}`).toEqual(
        expectedIds,
      );
    }
  });
});

describe('visit — amortized cancelFlag polling', () => {
  test('pre-cancelled flag bails immediately at visitedNodes === 0 without firing listeners', () => {
    const flag = new Int32Array(new SharedArrayBuffer(4));
    Atomics.store(flag, 0, 1);
    let fired = 0;
    const ast = {
      type: 'Program',
      body: [
        {
          type: 'ExpressionStatement',
          expression: { type: 'Identifier', name: 'a' },
        },
      ],
    } as unknown as ESTreeNode;
    const res = visit(
      ast,
      mergeListeners([
        { ruleName: 'c', listeners: { Program: () => fired++ } },
      ]),
      { cancelFlag: flag },
    );
    expect(res).toEqual({ cancelled: true, visitedNodes: 0 });
    expect(fired).toBe(0);
  });

  test('mid-visit cancellation stops traversal at the next 256-node checkpoint', () => {
    const flag = new Int32Array(new SharedArrayBuffer(4));
    const body = Array.from({ length: 400 }, (_, i) => ({
      type: 'ExpressionStatement',
      expression: { type: 'Identifier', name: `n${i}` },
    }));
    const ast = { type: 'Program', body } as unknown as ESTreeNode;
    let seen = 0;
    const res = visit(
      ast,
      mergeListeners([
        {
          ruleName: 'c',
          listeners: {
            Identifier() {
              seen++;
              if (seen === 5) Atomics.store(flag, 0, 1);
            },
          },
        },
      ]),
      { cancelFlag: flag },
    );
    expect(res.cancelled).toBe(true);
    expect(res.visitedNodes).toBe(256);
    expect(seen).toBeLessThan(400);
  });

  test('short-file cancellation flipped in Program listener is observed after traversal finishes', () => {
    const flag = new Int32Array(new SharedArrayBuffer(4));
    const ast = {
      type: 'Program',
      body: [
        {
          type: 'VariableDeclaration',
          kind: 'const',
          declarations: [
            {
              type: 'VariableDeclarator',
              id: { type: 'Identifier', name: 'v' },
              init: { type: 'Literal', value: 1 },
            },
          ],
        },
      ],
    } as unknown as ESTreeNode;
    const res = visit(
      ast,
      mergeListeners([
        {
          ruleName: 'c',
          listeners: {
            Program() {
              Atomics.store(flag, 0, 1);
            },
          },
        },
      ]),
      { cancelFlag: flag },
    );
    expect(res.cancelled).toBe(true);
    expect(res.visitedNodes).toBeLessThan(256);
  });

  test('empty listener map skips AST DFS in O(1) while still observing pre-cancellation', () => {
    let bodyAccessed = false;
    const ast = {
      type: 'Program',
      get body() {
        bodyAccessed = true;
        return [];
      },
    } as unknown as ESTreeNode;
    const empty = mergeListeners([
      { ruleName: 'empty-a', listeners: {} },
      { ruleName: 'empty-b', listeners: {} },
    ]);

    expect(visit(ast, empty)).toEqual({ cancelled: false, visitedNodes: 0 });
    expect(bodyAccessed).toBe(false);

    const flag = new Int32Array(new SharedArrayBuffer(4));
    Atomics.store(flag, 0, 1);
    expect(visit(ast, empty, { cancelFlag: flag })).toEqual({
      cancelled: true,
      visitedNodes: 0,
    });
    expect(bodyAccessed).toBe(false);
  });

  test('hoisted simple enter-only fast path preserves DFS order, leaf/Identifier traversal, error attribution, and nested visits', () => {
    const ast = {
      type: 'Program',
      body: [
        {
          type: 'ExpressionStatement',
          expression: {
            type: 'CallExpression',
            callee: {
              type: 'Identifier',
              name: 'plain',
              decorators: [],
            },
            arguments: [
              { type: 'Literal', value: 1, raw: '1' },
              { type: 'ThisExpression' },
              {
                type: 'Identifier',
                name: 'decorated',
                decorators: [
                  {
                    type: 'Decorator',
                    expression: { type: 'Identifier', name: 'dec' },
                  },
                ],
                typeAnnotation: {
                  type: 'TSTypeAnnotation',
                  typeAnnotation: {
                    type: 'TSTypeReference',
                    typeName: { type: 'Identifier', name: 'MyType' },
                  },
                },
              },
              {
                type: 'JSXElement',
                openingElement: {
                  type: 'JSXOpeningElement',
                  name: { type: 'JSXIdentifier', name: 'Div' },
                  attributes: [],
                  selfClosing: false,
                },
                children: [{ type: 'JSXText', value: 'hi', raw: 'hi' }],
                closingElement: {
                  type: 'JSXClosingElement',
                  name: { type: 'JSXIdentifier', name: 'Div' },
                },
              },
            ],
          },
        },
      ],
    } as unknown as ESTreeNode;

    const events: string[] = [];
    const errors: Array<{
      ruleName?: string;
      selector: string;
      type: string;
      msg: string;
    }> = [];
    const innerAst = {
      type: 'Program',
      body: [
        {
          type: 'ExpressionStatement',
          expression: { type: 'Identifier', name: 'nestedId' },
        },
      ],
    } as unknown as ESTreeNode;
    const innerMerged = mergeListeners([
      {
        ruleName: 'inner',
        listeners: {
          Identifier(node) {
            events.push(`inner:${(node as unknown as { name: string }).name}`);
          },
        },
      },
    ]);

    const simpleMerged = mergeListeners([
      {
        ruleName: 'rule-a',
        listeners: {
          Identifier(node) {
            const name = (node as unknown as { name: string }).name;
            events.push(`a:Id:${name}`);
            if (name === 'dec') {
              visit(innerAst, innerMerged);
              throw new Error('multi-slot-throw');
            }
          },
          Literal() {
            events.push('a:Lit');
            throw new Error('single-slot-throw');
          },
          JSXText() {
            events.push('a:JSXText');
          },
          JSXIdentifier(node) {
            events.push(
              `a:JSXId:${(node as unknown as { name: string }).name}`,
            );
          },
          ThisExpression() {
            events.push('a:This');
          },
        },
      },
      {
        ruleName: 'rule-b',
        listeners: {
          ':matches(Identifier, Decorator)'(node) {
            events.push(`b:match:${node.type}`);
          },
        },
      },
    ]);

    const res = visit(ast, simpleMerged, {
      onListenerError: ({ ruleName, selector, node, err }) => {
        errors.push({
          ruleName,
          selector,
          type: node.type,
          msg: err instanceof Error ? err.message : String(err),
        });
      },
    });
    expect(res.cancelled).toBe(false);
    // Bare `Identifier` (identifierCount=1) sorts before `:matches(Identifier, Decorator)` (identifierCount=2).
    expect(events).toEqual([
      'a:Id:plain',
      'b:match:Identifier',
      'a:Lit',
      'a:This',
      'a:Id:decorated',
      'b:match:Identifier',
      'b:match:Decorator',
      'a:Id:dec',
      'inner:nestedId',
      'b:match:Identifier',
      'a:Id:MyType',
      'b:match:Identifier',
      'a:JSXId:Div',
      'a:JSXText',
      'a:JSXId:Div',
    ]);
    expect(errors).toEqual([
      {
        ruleName: 'rule-a',
        selector: 'Literal',
        type: 'Literal',
        msg: 'single-slot-throw',
      },
      {
        ruleName: 'rule-a',
        selector: 'Identifier',
        type: 'Identifier',
        msg: 'multi-slot-throw',
      },
    ]);

    // Verify exact parity with the general DFS path (triggered by an exit listener).
    const generalEvents: string[] = [];
    const generalErrors: typeof errors = [];
    const generalMerged = mergeListeners([
      {
        ruleName: 'rule-a',
        listeners: {
          Identifier(node) {
            const name = (node as unknown as { name: string }).name;
            generalEvents.push(`a:Id:${name}`);
            if (name === 'dec') {
              visit(innerAst, innerMerged);
              throw new Error('multi-slot-throw');
            }
          },
          Literal() {
            generalEvents.push('a:Lit');
            throw new Error('single-slot-throw');
          },
          JSXText() {
            generalEvents.push('a:JSXText');
          },
          JSXIdentifier(node) {
            generalEvents.push(
              `a:JSXId:${(node as unknown as { name: string }).name}`,
            );
          },
          ThisExpression() {
            generalEvents.push('a:This');
          },
          'Program:exit'() {
            // Forces general DFS path without altering enter event sequence.
          },
        },
      },
      {
        ruleName: 'rule-b',
        listeners: {
          ':matches(Identifier, Decorator)'(node) {
            generalEvents.push(`b:match:${node.type}`);
          },
        },
      },
    ]);
    // Adjust innerMerged events capture for the general run comparison.
    const eventsBeforeGeneral = events.length;
    const generalRes = visit(ast, generalMerged, {
      onListenerError: ({ ruleName, selector, node, err }) => {
        generalErrors.push({
          ruleName,
          selector,
          type: node.type,
          msg: err instanceof Error ? err.message : String(err),
        });
      },
    });
    expect(generalRes).toEqual(res);
    expect(generalErrors).toEqual(errors);
    expect(events.slice(eventsBeforeGeneral)).toEqual(['inner:nestedId']);
    expect(generalEvents).toEqual(
      events
        .slice(0, eventsBeforeGeneral)
        .filter((e) => e !== 'inner:nestedId'),
    );

    // Rethrowing from onListenerError (e.g. FrameCancelled) must abort cleanly.
    const sentinel = new Error('abort-propagation');
    expect(() =>
      visit(ast, simpleMerged, {
        onListenerError: () => {
          throw sentinel;
        },
      }),
    ).toThrow(sentinel);
  });

  test('traverses 13,000-deep member expressions without stack overflow on simple, exit, and ancestry paths', () => {
    const depth = 13_000;
    let expr: Record<string, unknown> = { type: 'Identifier', name: 'x' };
    for (let i = 0; i < depth; i++) {
      expr = {
        type: 'MemberExpression',
        object: expr,
        property: { type: 'Identifier', name: 'p' },
        computed: false,
        optional: false,
      };
    }
    const ast = {
      type: 'Program',
      sourceType: 'script',
      body: [{ type: 'ExpressionStatement', expression: expr }],
    } as unknown as ESTreeNode;
    const expectedNodes = 2 * depth + 3;

    // 1. Simple enter-only fast path (`dfsSimple`)
    const simpleHits: string[] = [];
    const simpleMerged = mergeListeners([
      {
        ruleName: 'deep/enter',
        listeners: {
          Identifier(node) {
            const name = (node as unknown as { name: string }).name;
            if (name === 'x') simpleHits.push(name);
          },
        },
      },
    ]);
    expect(simpleMerged.simpleEnterDispatch).not.toBeNull();
    const simpleRes = visit(ast, simpleMerged);
    expect(simpleRes).toEqual({
      cancelled: false,
      visitedNodes: expectedNodes,
    });
    expect(simpleHits).toEqual(['x']);

    // 2. Exit listener path (`dfsGeneral` with hasAnyExit)
    const exitHits: string[] = [];
    const exitMerged = mergeListeners([
      {
        ruleName: 'deep/exit',
        listeners: {
          'Identifier:exit'(node) {
            const name = (node as unknown as { name: string }).name;
            if (name === 'x') exitHits.push(name);
          },
        },
      },
    ]);
    expect(exitMerged.simpleEnterDispatch).toBeNull();
    const exitRes = visit(ast, exitMerged);
    expect(exitRes).toEqual({ cancelled: false, visitedNodes: expectedNodes });
    expect(exitHits).toEqual(['x']);

    // 3. Ancestry + exit path (`dfsGeneral` with needsAncestry && hasAnyExit)
    const ancestryHits: string[] = [];
    const ancestryMerged = mergeListeners([
      {
        ruleName: 'deep/ancestry',
        listeners: {
          'MemberExpression > Identifier'(node) {
            const name = (node as unknown as { name: string }).name;
            if (name === 'x') ancestryHits.push('enter:x');
          },
          'MemberExpression > Identifier:exit'(node) {
            const name = (node as unknown as { name: string }).name;
            if (name === 'x') ancestryHits.push('exit:x');
          },
        },
      },
    ]);
    const ancestryRes = visit(ast, ancestryMerged);
    expect(ancestryRes).toEqual({
      cancelled: false,
      visitedNodes: expectedNodes,
    });
    expect(ancestryHits).toEqual(['enter:x', 'exit:x']);
  });
});
