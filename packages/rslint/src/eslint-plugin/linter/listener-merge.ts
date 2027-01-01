/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/**
 * Listener merging + AST traversal.
 *
 * Given N rules each returning their own listener map (from
 * `rule.create(ctx)` — the standard ESLint plugin API), merge them
 * into one dispatch table indexed by node type, and walk the AST
 * exactly once.
 *
 * Two selector classes:
 *
 *   - **Simple selector** — a bare node-type name like `'Identifier'` or
 *     `'CallExpression'`. Matched by exact equality on `node.type`. O(1).
 *   - **ESQuery selector** — anything more (e.g.
 *     `'CallExpression > MemberExpression'`, `'[name="foo"]'`). Matched
 *     by walking an esquery AST against the current node + ancestor stack.
 *     O(selectors × per-node).
 *
 * Cooperative cancellation poll: the visitor checks `Atomics.load(cancelFlag, 0)`
 * amortized every 256 visited nodes (plus entry and post-traversal checks so
 * short files also observe cancellation promptly); when the flag flips, the
 * walk bails and the caller treats the file as cancelled.
 */

import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';
import type { ESTreeNode } from '../../languages/js/types.js';
import type { ListenerFn } from './context.js';
import {
  VISITOR_KEYS,
  getVisitorKeys,
} from '../../languages/js/visitor-keys.js';

// Load `esquery` lazily from the bundled sibling CJS chunk (`esquery.cjs`) only
// when a rule registers a non-bare selector (bare node-type selectors like
// `Identifier` bypass esquery completely). Falls back to resolving `esquery`
// from node_modules when running unbundled TypeScript sources in tests.
const ESQUERY_OPTIONS = Object.freeze({
  visitorKeys: VISITOR_KEYS,
  fallback: getVisitorKeys,
});

const EMPTY_ANCESTRY: readonly ESTreeNode[] = Object.freeze([]);

type EsqueryApi = {
  readonly matches: (
    node: object,
    selector: object,
    ancestry: readonly object[],
    options?: object,
  ) => boolean;
  readonly parse: (s: string) => object;
};

const nodeRequire = createRequire(import.meta.url);
const ESQUERY_CHUNK = './esquery.cjs';
let cachedEsqueryApi: EsqueryApi | undefined;

function esquery(): EsqueryApi {
  if (cachedEsqueryApi !== undefined) return cachedEsqueryApi;
  const siblingPath = fileURLToPath(
    new URL(/* rspackIgnore: true */ ESQUERY_CHUNK, import.meta.url),
  );
  try {
    cachedEsqueryApi = nodeRequire(siblingPath) as EsqueryApi;
  } catch (err) {
    if (
      err !== null &&
      typeof err === 'object' &&
      'code' in err &&
      err.code === 'MODULE_NOT_FOUND'
    ) {
      cachedEsqueryApi = nodeRequire('esquery') as EsqueryApi;
    } else {
      throw err;
    }
  }
  return cachedEsqueryApi;
}

/**
 * One listener with rule attribution. A merged-map entry is a list of
 * these instead of a list of raw `ListenerFn`s — when the listener
 * throws, the visitor reports `ruleName` to the error handler so the
 * caller can write a structured `ruleErrors` record back to the
 * per-file lint result. Without attribution, the error reaches stderr
 * with only a selector string, and users can't tell which plugin
 * rule failed (multiple rules can register the same selector).
 */
interface TaggedListener {
  fn: ListenerFn;
  /** Source rule name, e.g. `'unicorn/no-null'`. Undefined when the
   *  listener was injected outside the per-rule pipeline (used by
   *  test fixtures / future internal traversal needs). */
  ruleName?: string;
}

/**
 * Input form for `mergeListeners`. Each entry pairs a rule's listener
 * map with the rule name used for error attribution. `ruleName`
 * omitted is acceptable but loses attribution: listener throws will
 * still be reported, but without telling the caller which rule was
 * responsible — that should only happen for non-rule traversal needs.
 */
export interface TaggedListenerMap {
  ruleName?: string;
  listeners: Record<string, ListenerFn | ListenerFn[]>;
}

/**
 * Esquery selector AST node — the minimal shape used by the cached analyses.
 * The canonical matcher receives the complete object returned by
 * `esquery.parse`; this interface intentionally describes only the fields
 * rslint itself reads.
 */
interface EsqSelector {
  type: string;
  value?: string | { type: string; value?: unknown };
  name?: string;
  operator?: string;
  selectors?: EsqSelector[];
  left?: EsqSelector;
  right?: EsqSelector;
  subject?: boolean;
}

type NodePredicate = (node: ESTreeNode) => boolean;
type FastMatcher = (
  node: ESTreeNode,
  ancestry: readonly ESTreeNode[],
) => boolean;

/**
 * Compiled `:has(...)` clause extracted out of a parsed `esquery` selector.
 *
 * Inside `esquery@1.7.0`, `case "has":` invokes bundled `estraverse.traverse`
 * with `{ keys: options.visitorKeys }`, whose `__initialize` copies all ~170
 * entries of `VISITOR_KEYS` via `Object.assign` on EVERY `:has()` candidate.
 * Rewriting `{ type: 'has', selectors }` to a synthetic `:class` node whose
 * name cannot collide with grammar-valid class names (`(` and `)` are
 * disallowed in `esquery`'s identifier token) lets `esquery`'s official
 * `options.matchClass` hook run a zero-copy DFS directly over `VISITOR_KEYS`
 * while delegating every sub-selector back to `esquery().matches`.
 */
interface CompiledHasClause {
  readonly id: string;
  readonly selectors: readonly EsqSelector[];
  readonly usesAncestry: boolean;
}

const HAS_CLASS_PREFIX = '__rslint_has(';
const EMPTY_HAS_CLAUSES: readonly CompiledHasClause[] = Object.freeze([]);
let nextHasClauseId = 0;

const BUILTIN_CLASS_SELECTORS: Readonly<
  Record<string, EsqSelector | undefined>
> = Object.freeze(
  Object.assign(Object.create(null) as Record<string, EsqSelector>, {
    statement: Object.freeze({ type: 'class', name: 'statement' }),
    declaration: Object.freeze({ type: 'class', name: 'declaration' }),
    pattern: Object.freeze({ type: 'class', name: 'pattern' }),
    expression: Object.freeze({ type: 'class', name: 'expression' }),
    function: Object.freeze({ type: 'class', name: 'function' }),
  }),
);

/** File-independent result of compiling one non-bare raw selector string. */
interface CompiledSelectorMetadata {
  readonly kind: 'compiled';
  /** Canonical `esquery.parse` result (with `:has` rewritten), deeply frozen. */
  readonly selector: EsqSelector;
  readonly attributeCount: number;
  readonly identifierCount: number;
  /** Conservative node-type anchors; `null` means the wildcard bucket. */
  readonly anchorTypes: readonly string[] | null;
  /** True when node-type bucketing already guarantees a 100% match. */
  readonly alwaysMatches: boolean;
  /** True when `esquery.matches` or `fastMatch` reads `ancestry`. */
  readonly usesAncestry: boolean;
  /** Exact fast-path predicate for simple attributes and 1-level `Parent > Child`. */
  readonly fastMatch: FastMatcher | null;
  /** Extracted `:has(...)` clauses owned by this compiled selector. */
  readonly hasClauses: readonly CompiledHasClause[];
}

/** A parse failure caches only its stable message; attribution stays per merge. */
interface InvalidSelectorMetadata {
  readonly kind: 'invalid';
  readonly message: string;
}

type SelectorCompilation = CompiledSelectorMetadata | InvalidSelectorMetadata;

// This module is evaluated independently inside every worker_threads isolate,
// so module ownership gives the cache exactly the worker lifetime: worker
// replacement or plugin-host reload drops the whole map naturally. Map
// insertion order implements bounded FIFO; cache hits deliberately do not
// promote entries.
const SELECTOR_COMPILATION_CACHE_MAX = 2048;
const selectorCompilationCache = new Map<string, SelectorCompilation>();

/**
 * Lookup/compile one non-bare selector. The key is the exact raw selector text
 * after the listener-direction suffix has been removed; no normalization makes
 * semantically similar spellings share metadata accidentally.
 */
function getSelectorCompilation(raw: string): SelectorCompilation {
  const cached = selectorCompilationCache.get(raw);
  if (cached !== undefined) return cached;

  const compilation = compileSelector(raw);
  if (selectorCompilationCache.size >= SELECTOR_COMPILATION_CACHE_MAX) {
    const oldest = selectorCompilationCache.keys().next();
    if (!oldest.done) selectorCompilationCache.delete(oldest.value);
  }
  selectorCompilationCache.set(raw, compilation);
  return compilation;
}

/** Pure, file/rule/context-independent selector compilation. */
function compileSelector(raw: string): SelectorCompilation {
  let selector: EsqSelector;
  try {
    selector = esquery().parse(raw) as EsqSelector;
  } catch (err) {
    // Keep only the stable text. The current file/rule attribution is attached
    // below every time this cached failure participates in a listener merge.
    return Object.freeze({
      kind: 'invalid',
      message: (err as Error).message,
    });
  }

  // Keep analysis outside the parse catch: only canonical esquery parse
  // failures are invalid selectors. An internal analysis bug must retain the
  // existing behavior of propagating rather than being mislabeled as plugin
  // input. All four static analyses run on the unmodified parse tree before
  // `:has(...)` nodes are rewritten to synthetic `:class` hooks.
  const { attributeCount, identifierCount } = analyzeSpecificity(selector);
  const anchors = extractAnchorTypes(selector);
  const anchorTypes = anchors == null ? null : Object.freeze([...anchors]);
  const alwaysMatches = isAlwaysMatchingSelector(selector);
  const usesAncestry = alwaysMatches ? false : selectorUsesAncestry(selector);
  const fastMatch = alwaysMatches
    ? null
    : compileFastMatcher(selector, anchorTypes);

  const rawHasClauses: CompiledHasClause[] = [];
  selector = rewriteHasSelectors(selector, rawHasClauses);

  // Parsed selector trees can contain arrays and RegExp instances. Freeze the
  // complete tree (and any extracted `:has` sub-selector trees) before sharing
  // across files so the cache cannot acquire matcher or caller state.
  deepFreezeSelectorValue(selector);
  const hasClauses =
    rawHasClauses.length === 0
      ? EMPTY_HAS_CLAUSES
      : (deepFreezeSelectorValue(rawHasClauses), rawHasClauses);
  return Object.freeze({
    kind: 'compiled',
    selector,
    attributeCount,
    identifierCount,
    anchorTypes,
    alwaysMatches,
    usesAncestry,
    fastMatch,
    hasClauses,
  });
}

function getAttrPath(obj: unknown, path: readonly string[]): unknown {
  let cur: unknown = obj;
  for (let i = 0; i < path.length; i++) {
    if (cur == null) return cur;
    cur = (cur as Record<string, unknown>)[path[i]];
  }
  return cur;
}

function compileAttrReader(
  path: readonly string[],
): (node: ESTreeNode) => unknown {
  if (path.length === 1) {
    const k0 = path[0];
    return (node) => (node as Record<string, unknown>)[k0];
  }
  if (path.length === 2) {
    const k0 = path[0];
    const k1 = path[1];
    return (node) => {
      const v0 = (node as Record<string, unknown>)[k0];
      return v0 == null ? v0 : (v0 as Record<string, unknown>)[k1];
    };
  }
  if (path.length === 3) {
    const k0 = path[0];
    const k1 = path[1];
    const k2 = path[2];
    return (node) => {
      const v0 = (node as Record<string, unknown>)[k0];
      if (v0 == null) return v0;
      const v1 = (v0 as Record<string, unknown>)[k1];
      return v1 == null ? v1 : (v1 as Record<string, unknown>)[k2];
    };
  }
  return (node) => getAttrPath(node, path);
}

function compileLiteralComparator(
  rawLiteral: unknown,
  negate: boolean,
): (actual: unknown) => boolean {
  // Exact esquery semantics: `"".concat(selector.value.value) === "".concat(actual)`.
  const expectedStr = ''.concat(rawLiteral as string);
  const expectedBool =
    expectedStr === 'true' ? true : expectedStr === 'false' ? false : undefined;
  const expectedNum = typeof rawLiteral === 'number' ? rawLiteral : undefined;

  let equals: (v: unknown) => boolean;
  if (expectedBool !== undefined) {
    equals = (v) => {
      if (v === expectedBool) return true;
      if (typeof v === 'boolean' || v === undefined || v === null) return false;
      if (typeof v === 'string') return v === expectedStr;
      return ''.concat(v as string) === expectedStr;
    };
  } else if (expectedNum !== undefined) {
    equals = (v) => {
      if (v === expectedNum) return true;
      if (typeof v === 'number' || v === undefined || v === null) return false;
      if (typeof v === 'string') return v === expectedStr;
      return ''.concat(v as string) === expectedStr;
    };
  } else {
    const matchUndefined = expectedStr === 'undefined';
    const matchNull = expectedStr === 'null';
    equals = (v) => {
      if (v === expectedStr) return true;
      if (typeof v === 'string') return false;
      if (v === undefined) return matchUndefined;
      if (v === null) return matchNull;
      return ''.concat(v as string) === expectedStr;
    };
  }
  return negate ? (v) => !equals(v) : equals;
}

function compileNodePredicate(
  sel: EsqSelector | undefined,
  exactBucketAnchor: string | null,
): NodePredicate | null {
  if (!sel || sel.subject) return null;
  switch (sel.type) {
    case 'wildcard':
      return () => true;
    case 'identifier': {
      if (typeof sel.value !== 'string') return null;
      if (exactBucketAnchor !== null && sel.value === exactBucketAnchor) {
        return () => true;
      }
      const exact = sel.value;
      const lower = exact.toLowerCase();
      return (node) => node.type === exact || node.type.toLowerCase() === lower;
    }
    case 'attribute': {
      if (typeof sel.name !== 'string' || sel.name.length === 0) return null;
      const path = sel.name.split('.');
      const read = compileAttrReader(path);
      if (sel.operator === undefined) {
        return (node) => read(node) != null;
      }
      if (
        (sel.operator === '=' || sel.operator === '!=') &&
        sel.value !== null &&
        typeof sel.value === 'object' &&
        sel.value.type === 'literal'
      ) {
        const cmp = compileLiteralComparator(
          sel.value.value,
          sel.operator === '!=',
        );
        return (node) => cmp(read(node));
      }
      return null;
    }
    case 'compound': {
      const subs = sel.selectors;
      if (!Array.isArray(subs) || subs.length === 0) return null;
      const predicates: NodePredicate[] = [];
      for (let i = 0; i < subs.length; i++) {
        const sub = subs[i];
        if (
          exactBucketAnchor !== null &&
          sub.type === 'identifier' &&
          !sub.subject &&
          sub.value === exactBucketAnchor
        ) {
          // Node type already matched by `esqueryByType` bucket lookup.
          continue;
        }
        const predicate = compileNodePredicate(sub, null);
        if (predicate === null) return null;
        predicates.push(predicate);
      }
      if (predicates.length === 0) return () => true;
      if (predicates.length === 1) return predicates[0];
      if (predicates.length === 2) {
        const p0 = predicates[0];
        const p1 = predicates[1];
        return (node) => p0(node) && p1(node);
      }
      return (node) => {
        for (let i = 0; i < predicates.length; i++) {
          if (!predicates[i](node)) return false;
        }
        return true;
      };
    }
    default:
      return null;
  }
}

/**
 * Compile exact fast-path matchers for:
 *   1. Simple attribute/type compounds (`Type[a.b="x"]`, `Type[flag=true]`,
 *      `Type[prop]`, `Type[a!=false]`, `[prop="x"]`, etc.)
 *   2. 1-level child combinators (`Parent > Child`, `Parent[a] > Child[b="x"]`)
 *      reading `ancestry[ancestry.length - 1]` directly without reversing or
 *      slicing `ancestry`.
 *
 * Returns `null` for all other selectors, which delegate to `esquery.matches`.
 */
function compileFastMatcher(
  sel: EsqSelector,
  anchorTypes: readonly string[] | null,
): FastMatcher | null {
  if (sel.subject) return null;
  const exactBucketAnchor =
    anchorTypes !== null && anchorTypes.length === 1 ? anchorTypes[0] : null;
  if (sel.type === 'child') {
    const rightPred = compileNodePredicate(sel.right, exactBucketAnchor);
    if (rightPred === null) return null;
    const leftPred = compileNodePredicate(sel.left, null);
    if (leftPred === null) return null;
    return (node, ancestry) => {
      const len = ancestry.length;
      return len > 0 && rightPred(node) && leftPred(ancestry[len - 1]);
    };
  }
  const nodePred = compileNodePredicate(sel, exactBucketAnchor);
  if (nodePred === null) return null;
  return (node) => nodePred(node);
}

/**
 * Bottom-up rewrite of `{ type: 'has', selectors }` into synthetic `:class`
 * hooks so nested `:has(... :has(...))` clauses are rewritten inner-first.
 */
function rewriteHasSelectors(
  node: EsqSelector,
  clauses: CompiledHasClause[],
): EsqSelector {
  if (Array.isArray(node.selectors)) {
    for (let i = 0; i < node.selectors.length; i++) {
      node.selectors[i] = rewriteHasSelectors(node.selectors[i], clauses);
    }
  }
  if (node.left) {
    node.left = rewriteHasSelectors(node.left, clauses);
  }
  if (node.right) {
    node.right = rewriteHasSelectors(node.right, clauses);
  }
  if (node.type === 'has') {
    const subs = Array.isArray(node.selectors) ? node.selectors : [];
    const usesAncestry = subs.some(selectorUsesAncestry);
    const id = `${HAS_CLASS_PREFIX}${nextHasClauseId++})`;
    clauses.push({
      id,
      selectors: subs.slice(),
      usesAncestry,
    });
    const replacement: EsqSelector = { type: 'class', name: id };
    if (node.subject) replacement.subject = true;
    return replacement;
  }
  return node;
}

/**
 * Evaluate a `:has(...)` clause via a zero-copy DFS over `VISITOR_KEYS`,
 * matching `esquery`'s exact `estraverse.traverse` contract:
 *   1. `rootNode` itself is tested first with empty `subAncestry` (`[]`),
 *      so leading combinators like `:has(> Child)` match at depth 1 via
 *      `exactNode` (`ancestry.length === 0`) and self-attributes match too.
 *   2. Descending into children prepends the parent so `subAncestry[0]` is
 *      the immediate parent, short-circuiting on the first `true`.
 *   3. When none of the sub-selectors read `ancestry`, `EMPTY_ANCESTRY` is
 *      passed directly with zero array allocations.
 */
function evaluateHasClause(
  clause: CompiledHasClause,
  rootNode: ESTreeNode,
  options: object,
): boolean {
  const subs = clause.selectors;
  const subCount = subs.length;
  if (subCount === 0) return false;

  if (!clause.usesAncestry) {
    const walkNoAncestry = (cur: ESTreeNode): boolean => {
      for (let i = 0; i < subCount; i++) {
        if (esquery().matches(cur, subs[i], EMPTY_ANCESTRY, options)) {
          return true;
        }
      }
      const keys =
        VISITOR_KEYS[(cur as { type: string }).type] ?? getVisitorKeys(cur);
      for (let i = 0; i < keys.length; i++) {
        const v = (cur as Record<string, unknown>)[keys[i]];
        if (v == null) continue;
        if (Array.isArray(v)) {
          for (let j = 0; j < v.length; j++) {
            const c = v[j];
            if (
              c &&
              typeof c === 'object' &&
              typeof (c as ESTreeNode).type === 'string'
            ) {
              if (walkNoAncestry(c as ESTreeNode)) return true;
            }
          }
        } else if (
          typeof v === 'object' &&
          typeof (v as ESTreeNode).type === 'string'
        ) {
          if (walkNoAncestry(v as ESTreeNode)) return true;
        }
      }
      return false;
    };
    return walkNoAncestry(rootNode);
  }

  const subAncestry: ESTreeNode[] = [];
  const walkWithAncestry = (cur: ESTreeNode): boolean => {
    for (let i = 0; i < subCount; i++) {
      if (esquery().matches(cur, subs[i], subAncestry, options)) {
        return true;
      }
    }
    const keys =
      VISITOR_KEYS[(cur as { type: string }).type] ?? getVisitorKeys(cur);
    if (keys.length > 0) {
      subAncestry.unshift(cur);
      for (let i = 0; i < keys.length; i++) {
        const v = (cur as Record<string, unknown>)[keys[i]];
        if (v == null) continue;
        if (Array.isArray(v)) {
          for (let j = 0; j < v.length; j++) {
            const c = v[j];
            if (
              c &&
              typeof c === 'object' &&
              typeof (c as ESTreeNode).type === 'string'
            ) {
              if (walkWithAncestry(c as ESTreeNode)) return true;
            }
          }
        } else if (
          typeof v === 'object' &&
          typeof (v as ESTreeNode).type === 'string'
        ) {
          if (walkWithAncestry(v as ESTreeNode)) return true;
        }
      }
      subAncestry.shift();
    }
    return false;
  };
  return walkWithAncestry(rootNode);
}

function createHasEsqueryOptions(
  hasClauseMap: ReadonlyMap<string, CompiledHasClause>,
): object {
  const options = Object.freeze({
    visitorKeys: VISITOR_KEYS,
    fallback: getVisitorKeys,
    matchClass(
      className: string,
      node: ESTreeNode,
      ancestry: readonly ESTreeNode[],
    ): boolean {
      const clause = hasClauseMap.get(className);
      if (clause !== undefined) {
        return evaluateHasClause(clause, node, options);
      }
      // Delegate standard (`:statement`, `:declaration`, `:pattern`,
      // `:expression`, `:function`) and unknown (`Unknown class name: ...`)
      // pseudo-classes back to `esquery` without `matchClass`.
      const builtin = BUILTIN_CLASS_SELECTORS[className.toLowerCase()];
      const classSelector = builtin ?? { type: 'class', name: className };
      return esquery().matches(node, classSelector, ancestry);
    },
  });
  return options;
}

function deepFreezeSelectorValue(value: unknown): void {
  if (value == null || typeof value !== 'object' || Object.isFrozen(value)) {
    return;
  }
  const record = value as Record<string, unknown>;
  // Freeze first so this remains safe if a future parser result contains a
  // cycle. The current esquery AST is acyclic.
  Object.freeze(value);
  for (const child of Object.values(record)) {
    deepFreezeSelectorValue(child);
  }
}

/**
 * A compiled esquery-style entry, keyed by listeners + raw text. Pre-
 * computed specificity lets the bucketed dispatch table sort once at
 * merge time instead of per visit — same fields ESLint v10's
 * `ESQueryParsedSelector` stores in `lib/linter/esquery.js`.
 *
 * Bare-type selectors (`Identifier`, `VariableDeclaration`, …) are
 * filed as entries too with `isSimple: true`. ESLint v10 unifies bare
 * and esquery into the same NodeEventGenerator dispatch so they
 * specificity-sort against each other; we mirror that here. `isSimple`
 * lets `fireEnter` skip the `esquery.matches` call (the anchor-type
 * bucket already filtered by `node.type`).
 */
interface EsqEntry {
  /** The parsed esquery selector. `null` for bare-type entries — no esquery match needed. */
  selector: object | null;
  raw: string;
  listeners: TaggedListener[];
  /** Number of attribute / field / nth-child selectors in the parsed AST. */
  attributeCount: number;
  /** Number of `identifier` selectors (a literal node-type name) in the parsed AST. */
  identifierCount: number;
  /** Cached conservative anchors for non-bare selectors. */
  anchorTypes: readonly string[] | null;
  /** True for bare-type selectors — skip `esquery.matches` and fire directly. */
  isSimple: boolean;
  /** True when dispatch bucketing guarantees a match with no `esquery.matches` call. */
  alwaysMatches: boolean;
  /** True when evaluating `selector` via `esquery.matches` or `fastMatch` reads `ancestry`. */
  usesAncestry: boolean;
  /** Exact fast-path predicate for simple attributes and 1-level `Parent > Child`. */
  fastMatch: FastMatcher | null;
  /** Extracted `:has(...)` clauses used by this entry (`[]` when none). */
  hasClauses: readonly CompiledHasClause[];
}

/**
 * Result of merging multiple rules' listener maps.
 *
 * `esqueryByType` is the hot-path bucket — same shape ESLint v10 uses
 * in `lib/linter/node-event-generator.js`. Each entry (bare-type OR
 * esquery) is filed under every node type its selector COULD match,
 * derived statically from the parsed selector AST (see
 * `extractAnchorTypes`, modelled on v10's `getPossibleTypes`). The
 * visitor then only runs `esquery.matches` on entries whose anchor set
 * contains the current `node.type`. Selectors with no extractable
 * anchor (e.g. `:not(...)`, attribute-only filters, raw class
 * selectors) fall into `byType.wildcard` and run on every node — same
 * fallback semantics as v10.
 *
 * Bare-type and esquery entries live in the SAME bucket so they share
 * the specificity sort. Pre-fix they had separate pipes (`simple` ran
 * first, then `esquery`), inverting cross-rule observation order vs
 * ESLint on mark-and-sweep style rules (where a `:matches(Identifier)`
 * raw sorts BEFORE bare `Identifier` because `':' < 'I'`).
 *
 * `esqueryList` is the flat catalog kept for diagnostics / debug / hot
 * reload — never iterated on the hot path. Maintained because the
 * bucketed map drops the "first-registration" iteration order needed
 * for cross-rule listener determinism, which is what the flat list
 * preserves.
 */
interface FlatListener {
  readonly fn: ListenerFn;
  readonly ruleName: string | undefined;
  readonly selector: string;
}

type SimpleDispatchTable = Record<
  string,
  FlatListener | FlatListener[] | undefined
>;

interface MergedListeners {
  esqueryList: {
    enter: EsqEntry[];
    exit: EsqEntry[];
  };
  esqueryByType: {
    /** anchor-type → entries known to potentially match nodes of that type. */
    enter: Map<string, EsqEntry[]>;
    exit: Map<string, EsqEntry[]>;
    /** entries whose anchor types could not be statically extracted (wildcards). */
    enterWildcard: EsqEntry[];
    exitWildcard: EsqEntry[];
  };
  /**
   * Flattened null-prototype dispatch table populated when there are zero exit
   * listeners, zero wildcard selectors, and every enter entry is `alwaysMatches`
   * (so `visit()` can skip `Map.get`, `EsqEntry` checks, and ancestry tracking).
   */
  simpleEnterDispatch: SimpleDispatchTable | null;
  /**
   * #3: selectors that failed to compile (an invalid esquery selector in a
   * plugin rule). Recorded here and skipped rather than thrown out of
   * `mergeListeners`; the caller surfaces them as per-rule `ruleErrors`.
   */
  selectorErrors: Array<{
    ruleName?: string;
    selector: string;
    message: string;
  }>;
  /** Per-merge `esquery` options with `matchClass` bound when `:has()` is present. */
  hasEsqueryOptions?: object;
}

/**
 * Merge an array of tagged listener maps into one dispatch table. Each
 * input is a `selector → ListenerFn` map paired with the rule name
 * used for error attribution.
 */
export function mergeListeners(
  maps: Array<TaggedListenerMap>,
): MergedListeners {
  const enterList: EsqEntry[] = [];
  const exitList: EsqEntry[] = [];
  const selectorErrors: MergedListeners['selectorErrors'] = [];

  // Dedup index: `raw → EsqEntry` per direction. ESLint v10's
  // NodeEventGenerator builds ONE EsqueryParsedSelector per (selector,
  // direction) pair, sharing it across every rule that registers the
  // selector. Pre-fix runner inserted a separate entry per rule, so a
  // selector registered by N rules produced N bucket entries with one
  // listener each. V8's `Array.sort` is unstable for buckets >10 with
  // equal `raw` strings, so cross-rule observation order could flip
  // depending on bucket size. Deduplicating to one entry whose
  // `listeners[]` preserves registration order matches ESLint exactly.
  let enterByRaw: Map<string, EsqEntry> | undefined;
  let exitByRaw: Map<string, EsqEntry> | undefined;

  for (const m of maps) {
    if (!m || !m.listeners) continue;
    const ruleName = m.ruleName;
    const map = m.listeners;
    for (const rawSelector of Object.keys(map)) {
      const isExit = rawSelector.endsWith(':exit');
      const cleanSelector = isExit ? rawSelector.slice(0, -5) : rawSelector;
      const fn = map[rawSelector];
      const rawListeners: ListenerFn[] = Array.isArray(fn)
        ? fn
        : fn
          ? [fn]
          : [];
      if (rawListeners.length === 0) continue;
      const tagged: TaggedListener[] = rawListeners.map((f) => ({
        fn: f,
        ruleName,
      }));

      const byRaw = isExit
        ? (exitByRaw ??= new Map<string, EsqEntry>())
        : (enterByRaw ??= new Map<string, EsqEntry>());
      const existing = byRaw.get(cleanSelector);
      if (existing) {
        // Same raw selector already registered (possibly by a
        // different rule) — extend its listener list in registration
        // order. Both bare-type and esquery dedup through here.
        existing.listeners.push(...tagged);
        continue;
      }

      let entry: EsqEntry;
      if (isSimpleSelector(cleanSelector)) {
        // Bare-type selector. Specificity equivalent to a single
        // `identifier` esquery (attributeCount=0, identifierCount=1)
        // — ESLint v10 computes the same numbers via esquery's parse.
        // `selector: null` flags "skip esquery.matches" in fireEnter.
        entry = {
          selector: null,
          raw: cleanSelector,
          attributeCount: 0,
          identifierCount: 1,
          anchorTypes: null,
          listeners: [...tagged],
          isSimple: true,
          alwaysMatches: true,
          usesAncestry: false,
          fastMatch: null,
          hasClauses: EMPTY_HAS_CLAUSES,
        };
      } else {
        const compilation = getSelectorCompilation(cleanSelector);
        if (compilation.kind === 'invalid') {
          selectorErrors.push({
            ruleName,
            selector: cleanSelector,
            message: compilation.message,
          });
          continue;
        }
        entry = {
          selector: compilation.selector,
          raw: cleanSelector,
          attributeCount: compilation.attributeCount,
          identifierCount: compilation.identifierCount,
          anchorTypes: compilation.anchorTypes,
          listeners: [...tagged],
          isSimple: false,
          alwaysMatches: compilation.alwaysMatches,
          usesAncestry: compilation.usesAncestry,
          fastMatch: compilation.fastMatch,
          hasClauses: compilation.hasClauses,
        };
      }
      byRaw.set(cleanSelector, entry);
      const target = isExit ? exitList : enterList;
      target.push(entry);
    }
  }

  // Build the per-anchor-type dispatch table from the flat lists.
  // For bare-type entries the anchor is the type name directly; for
  // esquery entries `bucketByAnchor` derives it via `extractAnchorTypes`.
  const enterBuckets =
    enterList.length > 0
      ? bucketByAnchor(enterList)
      : { byType: new Map<string, EsqEntry[]>(), wildcard: [] as EsqEntry[] };
  const exitBuckets =
    exitList.length > 0
      ? bucketByAnchor(exitList)
      : { byType: new Map<string, EsqEntry[]>(), wildcard: [] as EsqEntry[] };
  let simpleEnterDispatch: SimpleDispatchTable | null = null;
  if (
    exitList.length === 0 &&
    enterBuckets.wildcard.length === 0 &&
    enterList.length > 0 &&
    enterList.every((entry) => entry.alwaysMatches)
  ) {
    const table: SimpleDispatchTable = Object.create(
      null,
    ) as SimpleDispatchTable;
    for (const [nodeType, bucket] of enterBuckets.byType) {
      if (bucket.length === 1 && bucket[0].listeners.length === 1) {
        const entry = bucket[0];
        const listener = entry.listeners[0];
        table[nodeType] = {
          fn: listener.fn,
          ruleName: listener.ruleName,
          selector: entry.raw,
        };
      } else {
        const flat: FlatListener[] = [];
        for (let i = 0; i < bucket.length; i++) {
          const entry = bucket[i];
          const raw = entry.raw;
          const ls = entry.listeners;
          for (let j = 0; j < ls.length; j++) {
            flat.push({
              fn: ls[j].fn,
              ruleName: ls[j].ruleName,
              selector: raw,
            });
          }
        }
        table[nodeType] = flat;
      }
    }
    simpleEnterDispatch = table;
  }

  const merged: MergedListeners = {
    esqueryList: { enter: enterList, exit: exitList },
    esqueryByType: {
      enter: enterBuckets.byType,
      exit: exitBuckets.byType,
      enterWildcard: enterBuckets.wildcard,
      exitWildcard: exitBuckets.wildcard,
    },
    simpleEnterDispatch,
    selectorErrors,
  };

  let hasClauseMap: Map<string, CompiledHasClause> | null = null;
  for (let i = 0; i < enterList.length; i++) {
    const clauses = enterList[i].hasClauses;
    for (let j = 0; j < clauses.length; j++) {
      (hasClauseMap ??= new Map()).set(clauses[j].id, clauses[j]);
    }
  }
  for (let i = 0; i < exitList.length; i++) {
    const clauses = exitList[i].hasClauses;
    for (let j = 0; j < clauses.length; j++) {
      (hasClauseMap ??= new Map()).set(clauses[j].id, clauses[j]);
    }
  }
  if (hasClauseMap !== null) {
    merged.hasEsqueryOptions = createHasEsqueryOptions(hasClauseMap);
  }

  return merged;
}

/**
 * A single AST node's `type` is "simple" iff it matches `^[A-Z][a-zA-Z]+$`
 * — covering all standard ESTree / TS-ESLint node types. Anything more
 * complicated must go through esquery.
 */
function isSimpleSelector(s: string): boolean {
  // Reject empty, non-letter starting char, or anything containing
  // characters esquery would interpret (e.g. spaces, brackets, > +).
  return /^[A-Z][a-zA-Z]*$/.test(s);
}

/**
 * Static analysis of a parsed esquery selector AST. Returns the set of
 * node types this selector COULD match against — `null` means "could
 * match any type" (fall through to wildcard bucket).
 *
 * Mirrors ESLint v10's `analyzeSelector` in `lib/linter/esquery.js`
 * bit-for-bit (case set, union/intersection semantics, `:function`
 * pseudo-class expansion, attribute / nth-* returning null). Linked
 * to ESLint behavior so plugin rules registering esquery selectors
 * get the same per-type firing semantics whether they're hosted by
 * ESLint or rslint.
 */
/**
 * @internal — exported only for unit-test access. Mirrors ESLint v10's
 * `analyzeSelector` in `lib/linter/esquery.js`; callers should treat the
 * shape as private and route through `mergeListeners` in production.
 */
export function extractAnchorTypes(
  selector: EsqSelector,
): readonly string[] | null {
  switch (selector.type) {
    case 'identifier':
      return typeof selector.value === 'string' ? [selector.value] : null;

    case 'wildcard':
      return null;

    case 'not':
      // Negation can match any type — caller falls through to wildcard.
      return null;

    case 'matches': {
      const subs = selector.selectors ?? [];
      const each = subs.map(extractAnchorTypes);
      // If every sub-selector is typed, the union is the answer; if
      // any sub is wildcard, the whole match becomes wildcard.
      if (each.every((t) => t != null)) {
        // TS 5.5+ infers `(t) => t != null` as a `t is NonNullable<…>`
        // type predicate, so `each` is narrowed to `readonly string[][]`
        // here — no per-element cast needed.
        const merged = new Set<string>();
        for (const t of each) for (const v of t) merged.add(v);
        return [...merged];
      }
      return null;
    }

    case 'compound': {
      const subs = selector.selectors ?? [];
      const typed = subs
        .map(extractAnchorTypes)
        .filter((t): t is readonly string[] => t != null);
      // All components untyped → wildcard.
      if (typed.length === 0) return null;
      // Intersection across typed sub-components — a compound only
      // matches a node iff every typed sub-component matches it.
      let result = new Set<string>(typed[0]);
      for (let i = 1; i < typed.length; i++) {
        const next = new Set(typed[i]);
        result = new Set([...result].filter((v) => next.has(v)));
      }
      return [...result];
    }

    case 'child':
    case 'descendant':
    case 'sibling':
    case 'adjacent':
      // Binary combinators — the anchor is the RIGHT side (the node
      // being matched). `left` is the qualifier (e.g. `A > B` means
      // "B whose parent is A" → anchor = B).
      return selector.right ? extractAnchorTypes(selector.right) : null;

    case 'class':
      // Pseudo-class. v10 specifically expands `:function` to the
      // three function-bearing node types; everything else is wildcard.
      if (selector.name === 'function') {
        return [
          'FunctionDeclaration',
          'FunctionExpression',
          'ArrowFunctionExpression',
        ];
      }
      return null;

    // attribute / field / nth-child / nth-last-child / has — all
    // run on top of an outer node, no type information to extract.
    case 'attribute':
    case 'field':
    case 'nth-child':
    case 'nth-last-child':
    case 'has':
    default:
      return null;
  }
}

/**
 * File esquery entries into per-anchor-type buckets + wildcard list.
 * Returns a function callable as `getMatches(nodeType)` that yields
 * the entries the visitor should run through.
 *
 * Build is O(N_selectors × selector-AST-size); each entry is placed
 * in (#anchor-types) buckets, or in the wildcard list if no anchor
 * could be extracted. Lookup is then O(1) per node via Map.get plus
 * the wildcard array.
 */
function bucketByAnchor(entries: EsqEntry[]): {
  byType: Map<string, EsqEntry[]>;
  wildcard: EsqEntry[];
} {
  const byType = new Map<string, EsqEntry[]>();
  const wildcard: EsqEntry[] = [];
  for (const entry of entries) {
    // Bare-type entry: anchor is the raw type name directly. Bypass
    // `extractAnchorTypes` since selector is null.
    const anchors = entry.isSimple ? [entry.raw] : entry.anchorTypes;
    if (anchors == null) {
      wildcard.push(entry);
      continue;
    }
    for (const t of anchors) {
      const list = byType.get(t);
      if (list) list.push(entry);
      else byType.set(t, [entry]);
    }
  }
  // Sort each bucket + the wildcard list by ESLint v10's selector
  // specificity rule (`lib/linter/esquery.js::compare`):
  // attributeCount → identifierCount → raw string lexicographic.
  // Without this, rules that depend on a more-specific selector
  // firing AFTER a less-specific one on the same node (mark-and-sweep
  // patterns common in `@typescript-eslint` and `eslint-plugin-
  // unicorn`) get the wrong observation order.
  for (const list of byType.values()) list.sort(compareSpecificity);
  wildcard.sort(compareSpecificity);
  return { byType, wildcard };
}

function compareSpecificity(a: EsqEntry, b: EsqEntry): number {
  return (
    a.attributeCount - b.attributeCount ||
    a.identifierCount - b.identifierCount ||
    (a.raw <= b.raw ? -1 : 1)
  );
}

/**
 * Mirrors ESLint v10's `lib/linter/esquery.js::analyzeParsedSelector` —
 * counts attribute / field / nth-child / nth-last-child as attributes,
 * and bare `identifier` selectors (literal node-type names) as
 * identifiers. Both totals feed the specificity comparator.
 *
 * The walk shape matches `extractAnchorTypes` deliberately — same
 * recursion structure, different per-node accumulator. Keep the two
 * in lockstep when adding new selector grammar handling.
 */
function analyzeSpecificity(selector: EsqSelector): {
  attributeCount: number;
  identifierCount: number;
} {
  let attributeCount = 0;
  let identifierCount = 0;
  function walk(s: EsqSelector | undefined | null): void {
    if (!s) return;
    switch (s.type) {
      case 'identifier':
        identifierCount++;
        return;
      case 'wildcard':
        return;
      case 'attribute':
      case 'field':
      case 'nth-child':
      case 'nth-last-child':
        attributeCount++;
        return;
      case 'matches':
      case 'not':
      case 'compound':
        if (Array.isArray(s.selectors))
          for (const sub of s.selectors) walk(sub);
        return;
      case 'has':
        // ESLint v10's `analyzeParsedSelector` does NOT recurse into
        // `:has()` — the function only counts identifiers reachable
        // along the OUTER selector path. Treating `:has()` like
        // matches/not double-counts the inner identifiers and
        // inflates specificity (e.g.
        // `CallExpression:has(Identifier MemberExpression)` came out
        // at id=3 vs ESLint's id=1), reversing tie-breaks against
        // sibling selectors.
        return;
      case 'child':
      case 'descendant':
      case 'sibling':
      case 'adjacent':
        walk(s.left);
        walk(s.right);
        return;
      case 'class':
      default:
        // class / unknown — no contribution to counts.
        return;
    }
  }
  walk(selector);
  return { attributeCount, identifierCount };
}

/**
 * Selectors whose `extractAnchorTypes` dispatch bucket already guarantees a
 * 100% match: `*` (matches all nodes in wildcard), single `identifier`
 * (dispatched only to `[value]`), `:function` (dispatched only to the three
 * function node types), and `:matches(...)` unions thereof.
 */
function isAlwaysMatchingSelector(selector: EsqSelector): boolean {
  switch (selector.type) {
    case 'wildcard':
      return true;
    case 'identifier':
      return typeof selector.value === 'string';
    case 'class':
      return selector.name === 'function';
    case 'matches': {
      const subs = selector.selectors;
      return (
        Array.isArray(subs) &&
        subs.length > 0 &&
        subs.every(isAlwaysMatchingSelector)
      );
    }
    default:
      return false;
  }
}

/**
 * Determine whether `esquery.matches(node, selector, ancestry, ESQUERY_OPTIONS)`
 * can read `ancestry`. Mirrors `esquery`'s `generateMatcher`:
 *   - `wildcard`, `identifier`, `attribute`, and `has` (which traverses downward
 *     from `node` with its own fresh stack) never inspect outer `ancestry`;
 *   - `:function`, `:declaration`, and `:statement` inspect only `node.type`
 *     (`:expression` and `:pattern` inspect `ancestry[0]` for `MetaProperty`);
 *   - `matches`, `compound`, and `not` use ancestry iff any branch does;
 *   - combinators (`>`, ` `, `+`, `~`), `:nth-child`, `:nth-last-child`,
 *     `.field`, `exactNode`, and unknown nodes conservatively require `ancestry`.
 */
function selectorUsesAncestry(selector: EsqSelector): boolean {
  switch (selector.type) {
    case 'wildcard':
    case 'identifier':
    case 'attribute':
    case 'has':
      return false;
    case 'class': {
      if (typeof selector.name !== 'string') return true;
      if (selector.name.startsWith(HAS_CLASS_PREFIX)) return false;
      const lower = selector.name.toLowerCase();
      return (
        lower !== 'function' && lower !== 'declaration' && lower !== 'statement'
      );
    }
    case 'matches':
    case 'compound':
    case 'not':
      return Array.isArray(selector.selectors)
        ? selector.selectors.some(selectorUsesAncestry)
        : true;
    default:
      return true;
  }
}

/**
 * Linear merge of two pre-sorted EsqEntry arrays by specificity. Both
 * inputs are already sorted at `mergeListeners` time via
 * `compareSpecificity`; this merge keeps the combined sequence sorted
 * without allocating an intermediate array. Used by enter/exit dispatch
 * to interleave byType + wildcard bucket events in the order ESLint v10's
 * NodeEventGenerator produces them.
 */
function mergeByLinearMerge(
  byType: EsqEntry[] | undefined,
  wild: EsqEntry[],
  node: ESTreeNode,
  state: GeneralVisitState,
): void {
  let i = 0;
  let j = 0;
  if (!byType) {
    while (j < wild.length) fireGeneralEntry(wild[j++], node, state);
    return;
  }
  const bt = byType;
  while (i < bt.length && j < wild.length) {
    if (compareSpecificity(bt[i], wild[j]) <= 0)
      fireGeneralEntry(bt[i++], node, state);
    else fireGeneralEntry(wild[j++], node, state);
  }
  while (i < bt.length) fireGeneralEntry(bt[i++], node, state);
  while (j < wild.length) fireGeneralEntry(wild[j++], node, state);
}

/**
 * Cancellation: the runner allocates an Int32Array of length 1 in a
 * SharedArrayBuffer (one slot per task) and hands it to the worker. The
 * worker passes that view here as `cancelFlag`. Set to non-zero to
 * cancel; the traversal observes it via amortized `Atomics.load` checks
 * (every 256 visited nodes plus entry/exit) and bails out.
 * walker returns early.
 */
export interface VisitOptions {
  cancelFlag?: Int32Array;
  /**
   * Caught listener errors are reported here. The visitor itself does
   * NOT throw — a buggy rule must not abort the file. If `null`, errors
   * are swallowed silently; pass a function to log them.
   */
  onListenerError?: (info: {
    /** Source rule name, when known. Undefined for orphaned listeners
     *  (no rule attribution wired in by the caller). */
    ruleName?: string;
    /** Selector text that triggered this listener (raw, pre-parse). */
    selector: string;
    /** AST node visited when the listener threw. */
    node: ESTreeNode;
    /** Thrown value. */
    err: unknown;
  }) => void;
}

/** Result of a single-file visit. `cancelled` true means we bailed early. */
export interface VisitResult {
  cancelled: boolean;
  visitedNodes: number;
}

interface SimpleVisitState {
  readonly dispatch: SimpleDispatchTable;
  readonly cancelFlag: Int32Array | undefined;
  readonly errH: VisitOptions['onListenerError'];
  cancelled: boolean;
  visitedNodes: number;
}

interface GeneralVisitState {
  readonly enterMap: Map<string, EsqEntry[]>;
  readonly exitMap: Map<string, EsqEntry[]>;
  readonly enterWild: EsqEntry[];
  readonly exitWild: EsqEntry[];
  readonly hasEnterWild: boolean;
  readonly hasExitWild: boolean;
  readonly hasAnyExit: boolean;
  readonly needsAncestry: boolean;
  readonly hasEsqueryOptions: object | undefined;
  readonly cancelFlag: Int32Array | undefined;
  readonly errH: VisitOptions['onListenerError'];
  readonly ancestry: ESTreeNode[];
  readonly reversed: ESTreeNode[];
  reversedReady: boolean;
  reportedMatchErrors: Map<EsqEntry, Set<string>> | undefined;
  cancelled: boolean;
  visitedNodes: number;
}

function getReversedAncestry(state: GeneralVisitState): ESTreeNode[] {
  if (state.reversedReady) return state.reversed;
  const ancestry = state.ancestry;
  const reversed = state.reversed;
  const len = ancestry.length;
  reversed.length = len;
  for (let i = 0; i < len; i++) {
    reversed[i] = ancestry[len - 1 - i];
  }
  state.reversedReady = true;
  return reversed;
}

function fireGeneralEntry(
  entry: EsqEntry,
  node: ESTreeNode,
  state: GeneralVisitState,
): void {
  if (!entry.alwaysMatches) {
    let matched: boolean;
    try {
      matched =
        entry.fastMatch !== null
          ? entry.fastMatch(node, state.ancestry)
          : esquery().matches(
              node,
              entry.selector!,
              entry.usesAncestry ? getReversedAncestry(state) : EMPTY_ANCESTRY,
              entry.hasClauses.length > 0 &&
                state.hasEsqueryOptions !== undefined
                ? state.hasEsqueryOptions
                : ESQUERY_OPTIONS,
            );
    } catch (err) {
      const errH = state.errH;
      if (!errH) return;
      // Different branches of one selector can fail for different reasons.
      const message = err instanceof Error ? err.message : String(err);
      const messages =
        state.reportedMatchErrors?.get(entry) ?? new Set<string>();
      if (messages.has(message)) return;
      messages.add(message);
      (state.reportedMatchErrors ??= new Map()).set(entry, messages);
      const owners = new Set(
        entry.listeners.map((listener) => listener.ruleName),
      );
      for (const ruleName of owners) {
        errH({ ruleName, selector: entry.raw, node, err });
      }
      return;
    }
    if (!matched) return;
  }
  const listeners = entry.listeners;
  const errH = state.errH;
  for (let i = 0; i < listeners.length; i++) {
    const listener = listeners[i];
    try {
      listener.fn(node);
    } catch (err) {
      errH?.({
        ruleName: listener.ruleName,
        selector: entry.raw,
        node,
        err,
      });
    }
  }
}

function fireGeneralEnter(
  node: ESTreeNode,
  type: string,
  state: GeneralVisitState,
): void {
  if (state.hasEnterWild) {
    const byType = state.enterMap.get(type);
    state.reversedReady = false;
    if (byType !== undefined && byType.length > 0) {
      mergeByLinearMerge(byType, state.enterWild, node, state);
    } else {
      const wild = state.enterWild;
      for (let j = 0; j < wild.length; j++) {
        fireGeneralEntry(wild[j], node, state);
      }
    }
    return;
  }
  const byType = state.enterMap.get(type);
  if (byType !== undefined) {
    state.reversedReady = false;
    for (let i = 0; i < byType.length; i++) {
      fireGeneralEntry(byType[i], node, state);
    }
  }
}

function fireGeneralExit(
  node: ESTreeNode,
  type: string,
  state: GeneralVisitState,
): void {
  if (state.hasExitWild) {
    const byType = state.exitMap.get(type);
    state.reversedReady = false;
    if (byType !== undefined && byType.length > 0) {
      mergeByLinearMerge(byType, state.exitWild, node, state);
    } else {
      const wild = state.exitWild;
      for (let j = 0; j < wild.length; j++) {
        fireGeneralEntry(wild[j], node, state);
      }
    }
    return;
  }
  const byType = state.exitMap.get(type);
  if (byType !== undefined) {
    state.reversedReady = false;
    for (let i = 0; i < byType.length; i++) {
      fireGeneralEntry(byType[i], node, state);
    }
  }
}

// Private sentinel placed on the explicit traversal stack above a parent node
// so post-order ancestry pop / exit dispatch runs once all descendants finish.
const EXIT_MARKER = {} as ESTreeNode;

// Hoisted iterative fast-path DFS for simple enter-only `alwaysMatches`
// listener sets. Using an explicit stack avoids JS call-stack overflow on
// deeply nested ASTs (e.g. 13,000+ chained MemberExpressions) while preserving
// exact DFS pre-order and O(1) call stack depth.
function dfsSimple(root: ESTreeNode, state: SimpleVisitState): void {
  const stack: ESTreeNode[] = [root];
  const cancelFlag = state.cancelFlag;
  const dispatch = state.dispatch;
  const errH = state.errH;

  while (stack.length > 0) {
    const node = stack.pop()!;
    if (
      cancelFlag !== undefined &&
      (state.visitedNodes & 255) === 0 &&
      Atomics.load(cancelFlag, 0) !== 0
    ) {
      state.cancelled = true;
      return;
    }
    state.visitedNodes++;

    const type = (node as { type: string }).type;
    const slot = dispatch[type];
    if (slot !== undefined) {
      if (Array.isArray(slot)) {
        for (let i = 0; i < slot.length; i++) {
          const item = slot[i];
          try {
            item.fn(node);
          } catch (err) {
            errH?.({
              ruleName: item.ruleName,
              selector: item.selector,
              node,
              err,
            });
          }
        }
      } else {
        try {
          slot.fn(node);
        } catch (err) {
          errH?.({
            ruleName: slot.ruleName,
            selector: slot.selector,
            node,
            err,
          });
        }
      }
    }

    // Monomorphic fast paths for leaf nodes and Identifier (avoid VISITOR_KEYS
    // dictionary lookup and empty `decorators` array iteration on every leaf).
    if (
      type === 'Literal' ||
      type === 'ThisExpression' ||
      type === 'JSXText' ||
      type === 'JSXIdentifier'
    ) {
      continue;
    }
    if (type === 'Identifier') {
      // Push `typeAnnotation` before `decorators` so LIFO pop visits
      // `decorators` first, matching `VISITOR_KEYS.Identifier`.
      const ann = (node as { typeAnnotation?: unknown }).typeAnnotation;
      if (ann != null) {
        if (Array.isArray(ann)) {
          for (let j = ann.length - 1; j >= 0; j--) {
            const c = ann[j];
            if (c && typeof c === 'object' && (c as ESTreeNode).type) {
              stack.push(c as ESTreeNode);
            }
          }
        } else if (typeof ann === 'object' && (ann as ESTreeNode).type) {
          stack.push(ann as ESTreeNode);
        }
      }
      const dec = (node as { decorators?: unknown }).decorators;
      if (dec != null) {
        if (Array.isArray(dec)) {
          for (let j = dec.length - 1; j >= 0; j--) {
            const c = dec[j];
            if (c && typeof c === 'object' && (c as ESTreeNode).type) {
              stack.push(c as ESTreeNode);
            }
          }
        } else if (typeof dec === 'object' && (dec as ESTreeNode).type) {
          stack.push(dec as ESTreeNode);
        }
      }
      continue;
    }

    const keys = VISITOR_KEYS[type] ?? getVisitorKeys(node);
    for (let i = keys.length - 1; i >= 0; i--) {
      const v = (node as Record<string, unknown>)[keys[i]];
      if (v == null) continue;
      if (Array.isArray(v)) {
        for (let j = v.length - 1; j >= 0; j--) {
          const c = v[j];
          if (c && typeof c === 'object' && (c as ESTreeNode).type) {
            stack.push(c as ESTreeNode);
          }
        }
      } else if (typeof v === 'object' && (v as ESTreeNode).type) {
        stack.push(v as ESTreeNode);
      }
    }
  }
}

// Hoisted iterative general-path DFS preserving exact pre/post-order, ancestry
// stack, esquery matchers, exit listeners, and per-node error handling without
// JS call-stack depth limits.
function dfsGeneral(root: ESTreeNode, state: GeneralVisitState): void {
  const stack: ESTreeNode[] = [root];
  const cancelFlag = state.cancelFlag;
  const hasAnyExit = state.hasAnyExit;
  const needsAncestry = state.needsAncestry;
  const ancestry = state.ancestry;
  const trackExit = hasAnyExit || needsAncestry;

  while (stack.length > 0) {
    const node = stack.pop()!;
    if (node === EXIT_MARKER) {
      const exitNode = stack.pop()!;
      if (needsAncestry) ancestry.pop();
      if (hasAnyExit) {
        fireGeneralExit(exitNode, (exitNode as { type: string }).type, state);
      }
      continue;
    }

    // Amortize Atomics.load to every 256 visited nodes (still checking at
    // visitedNodes === 0 so pre-cancelled tasks bail immediately before
    // firing any listener).
    if (
      cancelFlag !== undefined &&
      (state.visitedNodes & 255) === 0 &&
      Atomics.load(cancelFlag, 0) !== 0
    ) {
      state.cancelled = true;
      return;
    }
    state.visitedNodes++;

    const type = (node as { type: string }).type;
    fireGeneralEnter(node, type, state);

    if (
      type === 'Literal' ||
      type === 'ThisExpression' ||
      type === 'JSXText' ||
      type === 'JSXIdentifier'
    ) {
      if (hasAnyExit) fireGeneralExit(node, type, state);
      continue;
    }

    if (type === 'Identifier') {
      const dec = (node as { decorators?: unknown }).decorators;
      const ann = (node as { typeAnnotation?: unknown }).typeAnnotation;
      const hasDec = dec != null && (!Array.isArray(dec) || dec.length > 0);
      if (!hasDec && ann == null) {
        if (hasAnyExit) fireGeneralExit(node, type, state);
        continue;
      }
      const markerIdx = stack.length;
      if (trackExit) stack.push(node, EXIT_MARKER);
      const beforeChildren = stack.length;
      if (ann != null) {
        if (Array.isArray(ann)) {
          for (let j = ann.length - 1; j >= 0; j--) {
            const c = ann[j];
            if (c && typeof c === 'object' && (c as ESTreeNode).type) {
              stack.push(c as ESTreeNode);
            }
          }
        } else if (typeof ann === 'object' && (ann as ESTreeNode).type) {
          stack.push(ann as ESTreeNode);
        }
      }
      if (hasDec) {
        if (Array.isArray(dec)) {
          for (let j = dec.length - 1; j >= 0; j--) {
            const c = dec[j];
            if (c && typeof c === 'object' && (c as ESTreeNode).type) {
              stack.push(c as ESTreeNode);
            }
          }
        } else if (typeof dec === 'object' && (dec as ESTreeNode).type) {
          stack.push(dec as ESTreeNode);
        }
      }
      if (stack.length > beforeChildren) {
        if (needsAncestry) ancestry.push(node);
      } else {
        if (trackExit) stack.length = markerIdx;
        if (hasAnyExit) fireGeneralExit(node, type, state);
      }
      continue;
    }

    // Child-key lookup mirrors ESLint v10's `lib/shared/traverser.js`
    // exactly: `visitorKeys[node.type]` is consulted first (O(1));
    // unknown types fall back to `getVisitorKeys` which delegates to
    // `eslint-visitor-keys`'s enumerable-key filter.
    const keys = VISITOR_KEYS[type] ?? getVisitorKeys(node);
    if (keys.length === 0) {
      if (hasAnyExit) fireGeneralExit(node, type, state);
      continue;
    }
    const markerIdx = stack.length;
    if (trackExit) stack.push(node, EXIT_MARKER);
    const beforeChildren = stack.length;
    for (let i = keys.length - 1; i >= 0; i--) {
      const v = (node as Record<string, unknown>)[keys[i]];
      if (v == null) continue;
      if (Array.isArray(v)) {
        for (let j = v.length - 1; j >= 0; j--) {
          const c = v[j];
          if (c && typeof c === 'object' && (c as ESTreeNode).type) {
            stack.push(c as ESTreeNode);
          }
        }
      } else if (typeof v === 'object' && (v as ESTreeNode).type) {
        stack.push(v as ESTreeNode);
      }
    }
    if (stack.length > beforeChildren) {
      if (needsAncestry) ancestry.push(node);
    } else {
      if (trackExit) stack.length = markerIdx;
      if (hasAnyExit) fireGeneralExit(node, type, state);
    }
  }
}

/**
 * Walk `root` once, dispatching to `merged`'s listeners. Maintains an
 * ancestor stack for ESQuery to use.
 */
export function visit(
  root: ESTreeNode,
  merged: MergedListeners,
  opts: VisitOptions = {},
): VisitResult {
  const enterMap = merged.esqueryByType.enter;
  const exitMap = merged.esqueryByType.exit;
  const enterWild = merged.esqueryByType.enterWildcard;
  const exitWild = merged.esqueryByType.exitWildcard;
  const hasEnterWild = enterWild.length > 0;
  const hasExitWild = exitWild.length > 0;
  const hasAnyExit = exitMap.size > 0 || hasExitWild;
  const cancelFlag = opts.cancelFlag;

  // O(1) sound early exit when every rule returned `{}` (zero enter and exit
  // listeners): skip the entire AST DFS while still observing pre-cancellation.
  if (enterMap.size === 0 && !hasEnterWild && !hasAnyExit) {
    return {
      cancelled: cancelFlag !== undefined && Atomics.load(cancelFlag, 0) !== 0,
      visitedNodes: 0,
    };
  }

  // Fast path: enter-only, zero wildcards, all entries guaranteed `alwaysMatches`
  // (no esquery matching, no exit dispatch, no ancestry tracking).
  const simpleDispatch = merged.simpleEnterDispatch;
  if (simpleDispatch !== null) {
    const state: SimpleVisitState = {
      dispatch: simpleDispatch,
      cancelFlag,
      errH: opts.onListenerError,
      cancelled: false,
      visitedNodes: 0,
    };
    dfsSimple(root, state);
    if (
      !state.cancelled &&
      cancelFlag !== undefined &&
      Atomics.load(cancelFlag, 0) !== 0
    ) {
      state.cancelled = true;
    }
    return {
      cancelled: state.cancelled,
      visitedNodes: state.visitedNodes,
    };
  }

  // Elide per-node `ancestry.push` / `ancestry.pop` whenever no active
  // selector reads `ancestry` (`isSimple`, `alwaysMatches`, `[attr=...]`,
  // `:has(...)`, `:statement`, `:declaration`, and `:not`/`:matches` thereof).
  // `esquery` already WeakMap-caches a compiled matcher closure per frozen
  // selector AST (`MATCHER_CACHE`), so non-ancestry selectors pass
  // `EMPTY_ANCESTRY` directly without maintaining or reversing `ancestry`.
  const needsAncestry =
    merged.esqueryList.enter.some((entry) => entry.usesAncestry) ||
    merged.esqueryList.exit.some((entry) => entry.usesAncestry);

  // `ancestry` is the stack pushed by DFS (root first, immediate parent last);
  // `getReversedAncestry` reverses lazily for esquery (`ancestry[0]` = parent).
  // This storage belongs to one visit, including when a listener nests visits.
  const state: GeneralVisitState = {
    enterMap,
    exitMap,
    enterWild,
    exitWild,
    hasEnterWild,
    hasExitWild,
    hasAnyExit,
    needsAncestry,
    hasEsqueryOptions: merged.hasEsqueryOptions,
    cancelFlag,
    errH: opts.onListenerError,
    ancestry: [],
    reversed: [],
    reversedReady: false,
    reportedMatchErrors: undefined,
    cancelled: false,
    visitedNodes: 0,
  };

  dfsGeneral(root, state);
  // Check cancelFlag once more after traversal so short files (< 256 nodes)
  // that flip cancelFlag inside a listener still observe cancellation cleanly.
  if (
    !state.cancelled &&
    cancelFlag !== undefined &&
    Atomics.load(cancelFlag, 0) !== 0
  ) {
    state.cancelled = true;
  }
  state.reversed.length = 0;
  return {
    cancelled: state.cancelled,
    visitedNodes: state.visitedNodes,
  };
}
