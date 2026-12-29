/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/**
 * ESLint-compatible `SourceCode` for plugins running inside the runner
 * Worker; tracks ESLint v10. Split from `context.ts` (which owns `report()`
 * wiring) — this file adapts `languages/js` data and operations to the
 * token/comment/scope/spacing/AST query APIs.
 *
 * Supported surface (members removed in v10 are intentionally absent):
 *
 *   text / ast / lines / hasBOM / scopeManager / visitorKeys / parserServices
 *   getText / getLines / getLocFromIndex / getIndexFromLoc
 *   getTokenBefore / After / getFirstToken / getLastToken / getTokens
 *     / getTokensBetween / getFirstTokens / getLastTokens / getTokensBefore
 *     / getTokensAfter / getTokenByRangeStart
 *     / getFirstTokenBetween / getFirstTokensBetween
 *     / getLastTokenBetween / getLastTokensBetween
 *   getCommentsBefore / After / getCommentsInside / getAllComments
 *   getScope / getDeclaredVariables / markVariableAsUsed / isGlobalReference
 *   getRange / getLoc / getAncestors
 *   getNodeByRangeIndex
 *   commentsExistBetween / isSpaceBetween
 *   getInlineConfigNodes
 *
 * Lazy resources (computed on first access, then cached on the
 * SourceCode instance):
 *
 *   - tokens / comments   queries materialize owned objects as needed
 *   - scopeManager        scope-factory thunk fires on first scope call
 */

// Language-owned canonical keys cover JavaScript, JSX and TypeScript.
// SourceCode metadata and structural queries share that child order.
import {
  VISITOR_KEYS as RUNNER_VISITOR_KEYS,
  getVisitorKeys,
} from '../../languages/js/visitor-keys.js';
import {
  buildLineStartOffsets,
  createLineCursor,
  offsetToLineColumn,
  type LineCursor,
  type LocPosition,
  type SourceLocation,
} from '../../languages/js/positions.js';
import {
  getDeclaredVariablesFromScopeManager,
  getScopeForNode,
  markVariableAsUsedInScopeChain,
  normalizeCountOpts,
  normalizeFilterOpts,
  normalizeSkipOpts,
  paddedTokenSlice,
} from './source-code-helpers.js';
import {
  buildToken,
  buildTokens,
  spanIndexStartingAtOrAfter,
  type Comment,
  type Token,
} from '../../languages/js/token-builder.js';
import type { ESTreeNode } from '../../languages/js/types.js';
import {
  parseExportedComment,
  parseGlobalComment,
  parseInlineDirective,
  type DisableDirective,
  type EngineDisableDirective,
  type ParsedInlineDirective,
} from './directive-comments.js';
import {
  normalizeGlobalAccess,
  type InlineGlobalEntry,
} from '../../languages/js/scope-factory.js';

export interface EngineInlineScopeConfig {
  readonly inlineGlobals?: Readonly<Record<string, InlineGlobalEntry>>;
  readonly exportedVariables?: ReadonlySet<string>;
}

const engineDisableDirectivesProviders = new WeakMap<
  SourceCode,
  () => readonly EngineDisableDirective[]
>();

const engineInlineScopeConfigProviders = new WeakMap<
  SourceCode,
  () => EngineInlineScopeConfig
>();

/**
 * Engine-internal accessor for a `SourceCode`'s parsed disable directives.
 * Shares the same single-pass comment parse cache as `getInlineConfigNodes()`
 * and `getDisableDirectives()`, while isolating suppression state from
 * plugin mutations to the public return values.
 */
export function getEngineDisableDirectives(
  sourceCode: SourceCode,
): readonly EngineDisableDirective[] {
  return engineDisableDirectivesProviders.get(sourceCode)?.() ?? [];
}

/**
 * Engine-internal accessor for a `SourceCode`'s file-level inline scope
 * directives (`global` / `globals` and `exported`). Reuses the single-pass
 * directive comment cache and isolates scope declarations from plugin comment
 * mutations.
 */
export function getEngineInlineScopeConfig(
  sourceCode: SourceCode,
): EngineInlineScopeConfig {
  return engineInlineScopeConfigProviders.get(sourceCode)?.() ?? {};
}

// ─────────────────────────────────────────────────────────────────────
// Types
// ─────────────────────────────────────────────────────────────────────

export interface SourceCode {
  text: string;
  ast: ESTreeNode;
  isESTree: boolean;
  lines: string[];
  hasBOM: boolean;
  scopeManager: unknown;
  /**
   * ESTree visitor keys map (`{ NodeType: [...childKeys] }`). v10
   * exposes this so rules can do their own traversal without pulling
   * `eslint-visitor-keys`. rslint ships the standard ESTree key set;
   * the runner doesn't yet support custom parsers, so this is static.
   */
  visitorKeys: Record<string, readonly string[]>;
  /** Services supplied by the file's parser, or an empty record. */
  parserServices: Record<string, unknown>;

  getText(node?: ESTreeNode, beforeCount?: number, afterCount?: number): string;
  getLines(): string[];
  getLocFromIndex(index: number): LocPosition;
  getIndexFromLoc(loc: LocPosition): number;
  getRange(node: ESTreeNode): [number, number];
  getLoc(node: ESTreeNode): SourceLocation;
  getAncestors(node: ESTreeNode): ESTreeNode[];
  getNodeByRangeIndex(index: number): ESTreeNode | null;

  // Tokens — singular accessors. ESLint's API accepts:
  //   number  → `skip` (skip N matches, return the (N+1)-th)
  //   Function → `filter` (per-token predicate; no skip)
  //   Object  → `{ skip?, filter?, includeComments? }`
  // See `TokenSkipOpts` below. Empirically verified against ESLint:
  //   getFirstToken(decl, 0) → first; (decl, 1) → 2nd; (decl, 2) → 3rd, etc.
  getTokenBefore(node: ESTreeNode, opts?: TokenSkipOpts): Token | null;
  getTokenAfter(node: ESTreeNode, opts?: TokenSkipOpts): Token | null;
  getFirstToken(node: ESTreeNode, opts?: TokenSkipOpts): Token | null;
  getLastToken(node: ESTreeNode, opts?: TokenSkipOpts): Token | null;
  // `opts` accepts ESLint's `Function|Object` filter form OR a numeric
  // `beforeCount`; when numeric, `afterCount` (the 3rd positional arg)
  // adds tokens after the node's range too — matching ESLint's
  // `getTokens(node, beforeCount, afterCount)` PaddedTokenCursor path.
  getTokens(
    node: ESTreeNode,
    opts?: TokenFilterOpts,
    afterCount?: number,
  ): Token[];
  // `opts` accepts ESLint's `Function|Object` filter form OR a numeric
  // `padding`; numeric padding adds that many tokens on BOTH sides of
  // the between-range — matching ESLint's `getTokensBetween(left, right,
  // padding)` PaddedTokenCursor path (before === after === padding).
  getTokensBetween(
    left: ESTreeNode,
    right: ESTreeNode,
    opts?: TokenFilterOpts,
  ): Token[];
  // Between two nodes — singular returns the {first,last} matching token
  // in the gap; plural returns up to `count` of them. Mirrors ESLint
  // v10's `SourceCode.getFirstTokenBetween` / `getFirstTokensBetween`
  // / `getLastTokenBetween` / `getLastTokensBetween`.
  getFirstTokenBetween(
    left: ESTreeNode,
    right: ESTreeNode,
    opts?: TokenSkipOpts,
  ): Token | null;
  getFirstTokensBetween(
    left: ESTreeNode,
    right: ESTreeNode,
    opts?: TokenCountOpts,
  ): Token[];
  getLastTokenBetween(
    left: ESTreeNode,
    right: ESTreeNode,
    opts?: TokenSkipOpts,
  ): Token | null;
  getLastTokensBetween(
    left: ESTreeNode,
    right: ESTreeNode,
    opts?: TokenCountOpts,
  ): Token[];
  // The plural getters accept ESLint's full options shape:
  //   number → `count` (cap on the number of tokens returned)
  //   Function → `filter` (per-token predicate)
  //   Object → `{ count, filter, includeComments }`
  // Matches ESLint's `lib/languages/js/source-code/token-store` API so
  // plugin rules using `{ filter, includeComments }` work without a shim.
  getFirstTokens(node: ESTreeNode, opts?: TokenCountOpts): Token[];
  getLastTokens(node: ESTreeNode, opts?: TokenCountOpts): Token[];
  getTokensBefore(node: ESTreeNode, opts?: TokenCountOpts): Token[];
  getTokensAfter(node: ESTreeNode, opts?: TokenCountOpts): Token[];
  getTokenByRangeStart(
    start: number,
    opts?: { includeComments?: boolean },
  ): Token | null;

  // Comments
  getCommentsBefore(node: ESTreeNode): Comment[];
  getCommentsAfter(node: ESTreeNode): Comment[];
  getCommentsInside(node: ESTreeNode): Comment[];
  getAllComments(): Comment[];
  /**
   * All code tokens AND comments merged into one stream sorted by `range[0]`
   * — ESLint's `SourceCode#tokensAndComments`. Stylistic whitespace rules
   * (`comma-spacing`, `no-multi-spaces`, `indent`, `indent-binary-ops`,
   * `space-in-parens`, ...) read this array directly.
   */
  readonly tokensAndComments: readonly Token[];
  // NOTE: `getJSDocComment(node)` was removed in ESLint v10 with no
  // replacement; rslint mirrors that removal. Rules that need adjacent
  // JSDoc can walk `getCommentsBefore(node)` themselves.

  // Spacing
  commentsExistBetween(left: ESTreeNode, right: ESTreeNode): boolean;
  isSpaceBetween(left: ESTreeNode, right: ESTreeNode): boolean;

  // Scope
  getScope(node?: ESTreeNode): unknown;
  getDeclaredVariables(node: ESTreeNode): unknown[];
  markVariableAsUsed(name: string, node?: ESTreeNode): boolean;
  /**
   * ESLint v9 `sourceCode.isGlobalReference(node)`. Returns true iff
   * `node` is an Identifier referencing a variable that lives in the
   * global scope AND has no in-source definition. Widely used by
   * community rules (unicorn, ESLint built-ins). See impl for the
   * exact semantics.
   */
  isGlobalReference(node: ESTreeNode): boolean;

  // Inline config
  getInlineConfigNodes(): Comment[];
  /**
   * ESLint v10's `sourceCode.getDisableDirectives()`. Returns the
   * parsed `eslint-disable*` / `eslint-enable` directives in the file
   * plus any parse problems (e.g. multi-line `eslint-disable-line`).
   * Plugin rules like `unicorn/no-abusive-eslint-disable` consume it
   * to report on directive shape.
   */
  getDisableDirectives(): {
    problems: Array<{
      ruleId: null;
      message: string;
      loc: { start: LocPosition; end: LocPosition };
    }>;
    directives: DisableDirective[];
  };
}

export type TokenFilterOpts =
  | { filter?: (t: Token) => boolean; includeComments?: boolean }
  | ((t: Token) => boolean)
  // Numeric padding — ESLint's `getTokens(node, beforeCount, afterCount)`
  // and `getTokensBetween(left, right, padding)` accept plain numbers
  // that route through `PaddedTokenCursor`, expanding the returned slice
  // by that many CODE tokens on each side. See `normalizeFilterOpts`.
  | number;

/**
 * Singular-token API options. Mirrors ESLint:
 *   - `number` → `skip` count (return the (skip+1)-th matching token)
 *   - `(t: Token) => boolean` → per-token predicate
 *   - object → `{ skip?, filter?, includeComments? }`
 *
 * The `skip` semantics caught us in the audit: `getFirstToken(node, 2)`
 * does NOT mean "first 2 tokens" — it means "skip the first 2 matches
 * and return the 3rd". Plugin code that uses bare numbers here is
 * almost always doing skip; treating the number as anything else
 * silently picks the wrong token. (Verified against ESLint:
 * `getFirstToken('const x = 1;', 2)` returns `=`.)
 */
export type TokenSkipOpts =
  | number
  | ((t: Token) => boolean)
  | {
      skip?: number;
      filter?: (t: Token) => boolean;
      includeComments?: boolean;
    };

/**
 * Plural-token API options. Mirrors ESLint:
 *   - `number` → maximum number of tokens to return
 *   - `(t: Token) => boolean` → per-token predicate
 *   - object → `{ count?, filter?, includeComments? }`
 *
 * `includeComments: true` interleaves comments with code tokens in
 * source order (the same order a single-pass lexer would emit them).
 * Plugins use this to inspect formatting (e.g. whether a comment
 * appears between two tokens).
 */
export type TokenCountOpts =
  | number
  | ((t: Token) => boolean)
  | {
      count?: number;
      filter?: (t: Token) => boolean;
      includeComments?: boolean;
    };

export interface SourceCodeBuildInput {
  text: string;
  ast: ESTreeNode;
  scopeManagerFactory: () => unknown;
  /**
   * Optional precomputed line-start offsets (matching `buildLineStartOffsets(text)`).
   * When provided, `SourceCode` reuses this table instead of rescanning `text`.
   */
  lineStarts?: readonly number[];
  /** Original-file BOM flag. Text has already had exactly one BOM removed. */
  hasBOM?: boolean;
  /**
   * Optional parser-emitted comments. When provided, `getAllComments`
   * and any comment-only access path builds the ESLint-shape Comment[] from
   * these directly (cheap O(N_comments) shape adapter) instead of triggering
   * the full text tokenizer just to recover the same comments. Tokenize is
   * still invoked lazily if a rule asks for the full token stream.
   *
   * Shape from the Go frame: `{ type: 'Line' | 'Block' | 'Shebang', value, start, end }`.
   * Standalone callers that omit a leading shebang entry still get one
   * synthesized when `text` starts with `#!`, matching ESLint's getAllComments
   * contract on shebang files.
   */
  parsedComments?: ReadonlyArray<{
    type: 'Line' | 'Block' | 'Shebang';
    value: string;
    start: number;
    end: number;
  }>;
  /**
   * Compact Go-projected comment triples `[kind, start, end, ...]`
   * (`kind`: `0 = Line`, `1 = Block`, `2 = Shebang`; UTF-16 offsets).
   * Materializes `Comment[]` lazily on first comment API access and allows
   * inline-directive scanning and span queries directly without allocating
   * intermediate comment objects.
   */
  parsedCommentData?: Uint32Array;
  /**
   * Owned Go-projected token columns with UTF-16 offsets. Queries materialize
   * ordinary token objects on demand; complete public arrays reuse these same
   * objects. When omitted, the token stream is empty.
   */
  parsedTokens?: {
    types: Uint8Array;
    starts: Uint32Array;
    ends: Uint32Array;
  };
}

// ─────────────────────────────────────────────────────────────────────
// Internal helpers
// ─────────────────────────────────────────────────────────────────────

/**
 * ECMAScript line-terminator regex. Spec (§ 11.3 LineTerminator):
 * U+000A LF, U+000D CR, U+2028 LINE SEPARATOR, U+2029 PARAGRAPH SEPARATOR.
 * A `
` pair counts as ONE terminator. Exported as a module-level
 * constant so the `lines` getter / split path stays in lockstep with
 * `buildLineStartOffsets` (the offset-computing side of the same
 * terminator definition).
 */
export const LINE_TERMINATOR_RE = /\r\n|[\r\n\u2028\u2029]/g;

const MONOTONIC_CHILD_ARRAY_MIN_LEN = 16;
const monotonicChildArrays = new WeakMap<readonly unknown[], boolean>();

/**
 * Verify once per AST child array whether all elements are valid AST nodes
 * with non-overlapping monotonic ranges (`prev.range[1] <= cur.range[0]`),
 * enabling O(log M) binary search in `getNodeByRangeIndex`.
 */
function isMonotonicNodeArray(arr: readonly unknown[]): boolean {
  const cached = monotonicChildArrays.get(arr);
  if (cached !== undefined) return cached;
  let prevEnd = -Infinity;
  let monotonic = true;
  for (let i = 0; i < arr.length; i++) {
    const el = arr[i] as ESTreeNode | null | undefined;
    if (
      !el ||
      typeof el !== 'object' ||
      typeof el.type !== 'string' ||
      el.type.length === 0 ||
      !Array.isArray(el.range)
    ) {
      monotonic = false;
      break;
    }
    const start = el.range[0];
    const end = el.range[1];
    if (
      typeof start !== 'number' ||
      typeof end !== 'number' ||
      !(prevEnd <= start && start <= end)
    ) {
      monotonic = false;
      break;
    }
    prevEnd = end;
  }
  monotonicChildArrays.set(arr, monotonic);
  return monotonic;
}

/**
 * Build ESLint-shape `Comment[]` from the Go-projected compact comment list.
 *
 * Go projects `{ type: 'Line' | 'Block' | 'Shebang', value, start, end }`.
 * ESLint rules expect `{ type, value, range: [start, end], loc: {start, end} }`
 * where loc positions are 1-indexed line + 0-indexed column. Building
 * those four extra fields per comment is O(N_comments) and skips the
 * O(text_length) full text scan that a full-text scan would have
 * paid for the same comment list.
 *
 * Shebang handling: Go frames project shebang trivia directly (`type: 'Shebang'`).
 * Standalone `createSourceCode` callers that omit it fall back to detecting a
 * leading `#!` prefix on `text` so `getAllComments` matches ESLint bit-for-bit.
 */
function buildCommentsFromParsed(
  parsedComments: ReadonlyArray<{
    type: 'Line' | 'Block' | 'Shebang';
    value: string;
    start: number;
    end: number;
  }>,
  text: string,
  lso: readonly number[],
): Comment[] {
  const out: Comment[] = [];
  const cursor = createLineCursor(lso);
  // Go frames project shebang trivia directly (`type: 'Shebang'`). Keep the
  // leading `#!` fallback only when a standalone caller omits it.
  const hasProjectedShebang =
    parsedComments.length > 0 && parsedComments[0].type === 'Shebang';
  const hasShebang =
    !hasProjectedShebang &&
    text.charCodeAt(0) === 0x23 /* # */ &&
    text.charCodeAt(1) === 0x21; /* ! */
  for (let i = 0; i < parsedComments.length; i++) {
    const c = parsedComments[i];
    // SourceCode's direct API also accepts a caller-provided leading Line entry.
    const isShebangEntry = hasShebang && i === 0 && c.start === 0;
    out.push({
      type: isShebangEntry ? 'Shebang' : c.type,
      value: c.value,
      range: [c.start, c.end],
      loc: cursor.locFromRange(c.start, c.end),
    });
  }
  if (hasShebang && !(out.length > 0 && out[0].type === 'Shebang')) {
    let end = text.length;
    for (let k = 2; k < text.length; k++) {
      const cc = text.charCodeAt(k);
      // ECMAScript LineTerminator: LF, CR, LS (U+2028), PS (U+2029).
      if (cc === 0x0a || cc === 0x0d || cc === 0x2028 || cc === 0x2029) {
        end = k;
        break;
      }
    }
    out.unshift({
      type: 'Shebang',
      value: text.slice(2, end),
      range: [0, end],
      loc: cursor.locFromRange(0, end),
    });
  }
  return out;
}

function buildCommentsFromData(
  commentData: Uint32Array,
  text: string,
  lso: readonly number[],
): Comment[] {
  const count = (commentData.length / 3) | 0;
  const out: Comment[] = [];
  const cursor = createLineCursor(lso);
  const hasProjectedShebang = count > 0 && commentData[0] === 2;
  const hasShebang =
    !hasProjectedShebang &&
    text.charCodeAt(0) === 0x23 /* # */ &&
    text.charCodeAt(1) === 0x21; /* ! */
  for (let i = 0; i < count; i++) {
    const base = i * 3;
    const kind = commentData[base];
    const start = commentData[base + 1];
    const end = commentData[base + 2];
    const isShebangEntry = hasShebang && i === 0 && start === 0;
    const type: Comment['type'] = isShebangEntry
      ? 'Shebang'
      : kind === 1
        ? 'Block'
        : kind === 2
          ? 'Shebang'
          : 'Line';
    const valueEnd =
      kind === 1 && end - start >= 4 && text.endsWith('*/', end)
        ? end - 2
        : end;
    out.push({
      type,
      value: text.slice(start + 2, valueEnd),
      range: [start, end],
      loc: cursor.locFromRange(start, end),
    });
  }
  if (hasShebang && !(out.length > 0 && out[0].type === 'Shebang')) {
    let end = text.length;
    for (let k = 2; k < text.length; k++) {
      const cc = text.charCodeAt(k);
      if (cc === 0x0a || cc === 0x0d || cc === 0x2028 || cc === 0x2029) {
        end = k;
        break;
      }
    }
    out.unshift({
      type: 'Shebang',
      value: text.slice(2, end),
      range: [0, end],
      loc: cursor.locFromRange(0, end),
    });
  }
  return out;
}

// ─────────────────────────────────────────────────────────────────────
// Factory
// ─────────────────────────────────────────────────────────────────────

/**
 * Construct a SourceCode. All non-trivial computations are lazy.
 */
export function createSourceCode(input: SourceCodeBuildInput): SourceCode {
  const text = input.text;
  const ast = input.ast;
  // `text` is already normalized by the Go generation; a second leading
  // U+FEFF is authored whitespace and must remain addressable by ranges.
  const hasBOM = input.hasBOM === true;

  // Lazy state — instantiated on first access of the relevant API family.
  let _lso: readonly number[] | null = input.lineStarts ?? null;
  let _tokens: Token[] | null = null;
  let _tokenCache: Array<Token | undefined> | null = null;
  let _comments: Comment[] | null = null;
  let _scope: unknown = null;
  let _scopeInit = false;
  // Caches a thrown scope-factory error. Pre-fix the `_scopeInit = true`
  // flip happened BEFORE the factory call, so a throwing factory left
  // `_scope = null` + `_scopeInit = true` permanently — every subsequent
  // `getScopeManager()` silently returned `null`, and scope-dependent
  // rules cascaded into `null` scopes with NO error recorded against
  // them. Caching the original error and re-throwing on every access
  // ensures each downstream consumer records its own `ruleErrors` entry.
  let _scopeError: Error | null = null;
  let _scopeCache: WeakMap<ESTreeNode, unknown> | null = null;
  let _globalRefCache: WeakMap<
    object,
    { refs: unknown; count: number; set: WeakSet<ESTreeNode> }
  > | null = null;
  let _parsedInlineDirectives: Array<{
    readonly commentIndex: number;
    readonly parsed: ParsedInlineDirective;
    readonly startLine: number;
    readonly startColumn: number;
    readonly endLine: number;
  }> | null = null;
  let _inlineConfigNodes: Comment[] | null = null;
  let _disableDirectives: ReturnType<
    SourceCode['getDisableDirectives']
  > | null = null;
  let _engineDisableDirectives: readonly EngineDisableDirective[] | null = null;
  let _engineInlineScopeConfig: EngineInlineScopeConfig | null = null;
  const ensureParsedInlineDirectives = (): ReadonlyArray<{
    readonly commentIndex: number;
    readonly parsed: ParsedInlineDirective;
    readonly startLine: number;
    readonly startColumn: number;
    readonly endLine: number;
  }> => {
    if (_parsedInlineDirectives != null) return _parsedInlineDirectives;
    const parsedComments = input.parsedComments;
    if (parsedComments !== undefined) {
      if (parsedComments.length === 0) {
        _parsedInlineDirectives = [];
        return _parsedInlineDirectives;
      }
      const hasShebang =
        text.charCodeAt(0) === 0x23 /* # */ &&
        text.charCodeAt(1) === 0x21; /* ! */
      const hasLeadingShebangEntry =
        hasShebang && parsedComments[0].start === 0;
      const commentIndexOffset = hasShebang && !hasLeadingShebangEntry ? 1 : 0;
      let cursor: LineCursor | null = null;
      const entries: Array<{
        readonly commentIndex: number;
        readonly parsed: ParsedInlineDirective;
        readonly startLine: number;
        readonly startColumn: number;
        readonly endLine: number;
      }> = [];
      // Parse directly from the immutable Go-projected comment offsets/values so
      // plugin mutations to `getAllComments()` / `ast.comments` (before or after
      // any directive query) cannot alter engine suppression boundaries, and
      // files without directives never materialize `Comment` AST nodes.
      for (let i = 0; i < parsedComments.length; i++) {
        if (hasLeadingShebangEntry && i === 0) continue;
        const c = parsedComments[i];
        const parsed = parseInlineDirective(c.type, c.value);
        if (parsed === null) continue;
        cursor ??= createLineCursor(getLso());
        const loc = cursor.locFromRange(c.start, c.end);
        entries.push({
          commentIndex: i + commentIndexOffset,
          parsed,
          startLine: loc.start.line,
          startColumn: loc.start.column,
          endLine: loc.end.line,
        });
      }
      _parsedInlineDirectives = entries;
      return entries;
    }
    const commentData = input.parsedCommentData;
    if (!commentData || commentData.length === 0) {
      _parsedInlineDirectives = [];
      return _parsedInlineDirectives;
    }
    const count = (commentData.length / 3) | 0;
    const hasShebang =
      text.charCodeAt(0) === 0x23 /* # */ &&
      text.charCodeAt(1) === 0x21; /* ! */
    const hasLeadingShebangEntry = hasShebang && commentData[1] === 0;
    const commentIndexOffset = hasShebang && !hasLeadingShebangEntry ? 1 : 0;
    let cursor: LineCursor | null = null;
    const entries: Array<{
      readonly commentIndex: number;
      readonly parsed: ParsedInlineDirective;
      readonly startLine: number;
      readonly startColumn: number;
      readonly endLine: number;
    }> = [];
    for (let i = 0; i < count; i++) {
      if (hasLeadingShebangEntry && i === 0) continue;
      const base = i * 3;
      const kind = commentData[base];
      if (kind === 2) continue;
      const start = commentData[base + 1];
      const end = commentData[base + 2];
      const type: Comment['type'] = kind === 1 ? 'Block' : 'Line';
      const valueEnd =
        kind === 1 && end - start >= 4 && text.endsWith('*/', end)
          ? end - 2
          : end;
      const parsed = parseInlineDirective(
        type,
        text.slice(start + 2, valueEnd),
      );
      if (parsed === null) continue;
      cursor ??= createLineCursor(getLso());
      const loc = cursor.locFromRange(start, end);
      entries.push({
        commentIndex: i + commentIndexOffset,
        parsed,
        startLine: loc.start.line,
        startColumn: loc.start.column,
        endLine: loc.end.line,
      });
    }
    _parsedInlineDirectives = entries;
    return entries;
  };
  // Cache for the merged tokens+comments stream produced by
  // `streamFor(true)`. SourceCode is single-file/single-threaded; once
  // the stream is built it's immutable for the rest of the file's
  // lifetime, so a single allocation suffices regardless of how many
  // rules call comment-aware token APIs (`getTokenBefore`, etc.).
  let _mergedStream: readonly Token[] | null = null;
  // Nonnegative entries refer to code-token indices; negative entries refer
  // to comments. Int32Array keeps merge order unboxed without constructing unseen tokens.
  let _mergedIndices: Int32Array | null = null;
  // Cache for `text.split(LINE_TERMINATOR_RE)`. Matches ESLint v10
  // (`SourceCode#lines` is computed once in the constructor and shared).
  let _lines: string[] | null = null;

  const getLso = (): readonly number[] => {
    if (_lso == null) {
      _lso = buildLineStartOffsets(text);
    }
    return _lso;
  };

  const ensureTokens = (): Token[] => {
    if (_tokens == null) {
      // Lazily rebuild Token[] from the Go-projected columnar token stream;
      // value is sliced from the original `text`, loc is line/column from `getLso()`. A
      // SourceCode built without parser tokens simply has an empty token stream.
      const pt = input.parsedTokens;
      if (pt && _tokenCache) {
        const tokens = _tokenCache as Token[];
        const lso = getLso();
        const cursor = createLineCursor(lso);
        for (let i = 0; i < tokens.length; i++) {
          tokens[i] =
            tokens[i] ??
            buildToken(
              pt.types[i],
              pt.starts[i],
              pt.ends[i],
              text,
              lso,
              cursor,
            );
        }
        _tokens = tokens;
        _tokenCache = null;
      } else {
        _tokens = pt
          ? buildTokens(pt.types, pt.starts, pt.ends, text, getLso())
          : [];
      }
      if (_mergedIndices) {
        const comments = ensureComments();
        if (comments.length > 0) {
          const merged = new Array<Token>(_mergedIndices.length);
          for (let k = 0; k < _mergedIndices.length; k++) {
            const index = _mergedIndices[k];
            merged[k] =
              index >= 0
                ? _tokens[index]
                : (comments[-index - 1] as unknown as Token);
          }
          _mergedStream = merged;
        } else {
          _mergedStream = _tokens;
        }
        _mergedIndices = null;
      }
    }
    return _tokens;
  };

  /**
   * Comments come from the Go-projected compact comment data (`parsedCommentData`
   * or `parsedComments`), built into ESLint-shape `Comment[]` on first access
   * (`getAllComments`, `applyDisableDirectives`, rules like `ban-ts-comment`).
   * When absent, the SourceCode simply has no comments.
   */
  const ensureComments = (): Comment[] => {
    if (_comments == null) {
      const pc = input.parsedComments;
      const pcd = input.parsedCommentData;
      const hasLeadingShebang =
        text.charCodeAt(0) === 0x23 /* # */ &&
        text.charCodeAt(1) === 0x21; /* ! */
      if (pc !== undefined) {
        _comments =
          pc.length === 0 && !hasLeadingShebang
            ? []
            : buildCommentsFromParsed(pc, text, getLso());
      } else if (pcd !== undefined) {
        _comments =
          pcd.length === 0 && !hasLeadingShebang
            ? []
            : buildCommentsFromData(pcd, text, getLso());
      } else {
        _comments = [];
      }
    }
    return _comments;
  };

  // Query whether any comment lies completely within `[startOffset, endOffset]`
  // without materializing `Comment[]` when backed by `parsedCommentData`.
  const hasCommentBetweenRaw = (
    startOffset: number,
    endOffset: number,
  ): boolean => {
    if (_comments !== null || input.parsedCommentData === undefined) {
      const comments = ensureComments();
      const idx = spanIndexStartingAtOrAfter(comments, startOffset);
      return idx >= 0 && comments[idx].range[1] <= endOffset;
    }
    const data = input.parsedCommentData;
    const count = (data.length / 3) | 0;
    if (
      startOffset <= 0 &&
      (count === 0 || (data[0] !== 2 && data[1] !== 0)) &&
      text.charCodeAt(0) === 0x23 /* # */ &&
      text.charCodeAt(1) === 0x21 /* ! */
    ) {
      const comments = ensureComments();
      const idx = spanIndexStartingAtOrAfter(comments, startOffset);
      return idx >= 0 && comments[idx].range[1] <= endOffset;
    }
    if (count === 0) return false;
    let lo = 0;
    let hi = count;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (data[mid * 3 + 1] < startOffset) lo = mid + 1;
      else hi = mid;
    }
    return lo < count && data[lo * 3 + 2] <= endOffset;
  };

  // Queries need offsets and their candidate tokens, not the entire object
  // stream. Once exposed, a token's mutable range takes precedence over its
  // columns. Full-stream APIs reuse every previously returned object.
  const tokenCount = (): number =>
    _tokens?.length ?? input.parsedTokens?.types.length ?? 0;
  const tokenStart = (index: number): number => {
    if (_tokens) return _tokens[index].range[0];
    const token = _tokenCache?.[index];
    return token ? token.range[0] : input.parsedTokens!.starts[index];
  };
  const tokenEnd = (index: number): number => {
    if (_tokens) return _tokens[index].range[1];
    const token = _tokenCache?.[index];
    return token ? token.range[1] : input.parsedTokens!.ends[index];
  };
  const tokenAt = (index: number): Token => {
    if (_tokens) return _tokens[index];
    const cached = _tokenCache?.[index];
    if (cached) return cached;
    const pt = input.parsedTokens!;
    const token = buildToken(
      pt.types[index],
      pt.starts[index],
      pt.ends[index],
      text,
      getLso(),
    );
    (_tokenCache ??= new Array<Token | undefined>(pt.types.length))[index] =
      token;
    return token;
  };
  const mergedIndices = (): Int32Array => {
    if (_mergedIndices) return _mergedIndices;
    const comments = ensureComments();
    let indices = new Int32Array(tokenCount() + comments.length);
    let count = 0;
    let i = 0,
      j = 0;
    const append = (value: number): void => {
      if (count >= indices.length) {
        const grown = new Int32Array(Math.max(16, indices.length * 2));
        grown.set(indices);
        indices = grown;
      }
      indices[count++] = value;
    };
    while (i < tokenCount() && j < comments.length) {
      if (tokenStart(i) <= comments[j].range[0]) append(i++);
      else append(-++j);
    }
    while (i < tokenCount()) append(i++);
    while (j < comments.length) append(-++j);
    // Range getters can change a public stream during the merge.
    // The initial length is a capacity hint; retain the actual merged size.
    return (_mergedIndices =
      count === indices.length ? indices : indices.subarray(0, count));
  };
  const streamCount = (include: boolean): number =>
    include ? (_mergedStream?.length ?? mergedIndices().length) : tokenCount();
  const streamStart = (index: number, include: boolean): number => {
    if (!include) return tokenStart(index);
    if (_mergedStream) return _mergedStream[index].range[0];
    const entry = mergedIndices()[index];
    return entry >= 0
      ? tokenStart(entry)
      : ensureComments()[-entry - 1].range[0];
  };
  const streamEnd = (index: number, include: boolean): number => {
    if (!include) return tokenEnd(index);
    if (_mergedStream) return _mergedStream[index].range[1];
    const entry = mergedIndices()[index];
    return entry >= 0 ? tokenEnd(entry) : ensureComments()[-entry - 1].range[1];
  };
  const streamAt = (index: number, include: boolean): Token => {
    if (!include) return tokenAt(index);
    if (_mergedStream) return _mergedStream[index];
    const entry = mergedIndices()[index];
    return entry >= 0
      ? tokenAt(entry)
      : (ensureComments()[-entry - 1] as unknown as Token);
  };
  const tokenIndexAtOrAfter = (offset: number, include = false): number => {
    const count = streamCount(include);
    let lo = 0,
      hi = count;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (streamStart(mid, include) < offset) lo = mid + 1;
      else hi = mid;
    }
    return lo < count ? lo : -1;
  };
  const tokenIndexEndingAtOrBefore = (
    offset: number,
    include = false,
  ): number => {
    let lo = 0,
      hi = streamCount(include);
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (streamEnd(mid, include) <= offset) lo = mid + 1;
      else hi = mid;
    }
    return lo - 1;
  };

  /**
   * Build a tokens-OR-tokens+comments stream sorted by `range[0]`.
   *
   * tokens and comments are each already sorted (parser-emit order),
   * and they don't overlap (a comment never has the same span as a
   * code token), so a linear merge is enough — no full sort needed.
   * Falls back to the tokens array as-is when comments aren't wanted,
   * avoiding the merge cost on the hot path.
   */
  const fullStreamFor = (include: boolean): readonly Token[] => {
    const tokens = ensureTokens();
    if (!include) return tokens;
    if (_mergedStream != null) return _mergedStream;
    const comments = ensureComments();
    if (_mergedStream != null) return _mergedStream;
    if (comments.length === 0) {
      _mergedStream = tokens;
      return tokens;
    }
    const merged: Token[] = [];
    let i = 0,
      j = 0;
    while (i < tokens.length && j < comments.length) {
      if (tokens[i].range[0] <= comments[j].range[0]) merged.push(tokens[i++]);
      // Comments are shape-compatible with Token (type, value, range, loc)
      // — ESLint exposes them via the same SourceCode#getTokens API when
      // `includeComments` is on. Cast keeps the TS signature simple.
      else merged.push(comments[j++] as unknown as Token);
    }
    while (i < tokens.length) merged.push(tokens[i++]);
    while (j < comments.length) merged.push(comments[j++] as unknown as Token);
    _mergedStream = merged;
    return merged;
  };

  // Private views keep query loops identical for sparse columns and public
  // arrays. They expose no indexed properties or proxies to plugins.
  const codeStream = {
    get length(): number {
      return streamCount(false);
    },
    at: (index: number): Token => streamAt(index, false),
    startAt: (index: number): number => streamStart(index, false),
    endAt: (index: number): number => streamEnd(index, false),
    indexAtOrAfter: (offset: number): number => tokenIndexAtOrAfter(offset),
    indexEndingAtOrBefore: (offset: number): number =>
      tokenIndexEndingAtOrBefore(offset),
    slice: (start: number, endExclusive: number): Token[] => {
      if (_tokens) return _tokens.slice(start, endExclusive);
      const len = endExclusive - start;
      if (!(len > 0)) return [];
      const out = new Array<Token>(len);
      for (let i = 0; i < len; i++) {
        out[i] = tokenAt(start + i);
      }
      return out;
    },
  };
  const commentStream = {
    get length(): number {
      return streamCount(true);
    },
    at: (index: number): Token => streamAt(index, true),
    startAt: (index: number): number => streamStart(index, true),
    endAt: (index: number): number => streamEnd(index, true),
    indexAtOrAfter: (offset: number): number =>
      tokenIndexAtOrAfter(offset, true),
    indexEndingAtOrBefore: (offset: number): number =>
      tokenIndexEndingAtOrBefore(offset, true),
  };
  const streamFor = (include: boolean): typeof commentStream => {
    if (!include) return codeStream;
    const comments = ensureComments();
    if (comments.length === 0 && _mergedStream == null) {
      return codeStream;
    }
    if (_mergedStream == null) {
      if (_tokens != null) fullStreamFor(true);
      else mergedIndices();
    }
    return commentStream;
  };

  // Scope — lazy
  const getScopeManager = (): unknown => {
    if (_scopeError != null) throw _scopeError;
    if (!_scopeInit) {
      _scopeInit = true;
      try {
        _scope = input.scopeManagerFactory();
      } catch (err) {
        _scopeError = err instanceof Error ? err : new Error(String(err));
        throw _scopeError;
      }
    }
    return _scope;
  };

  // Scope helpers (getScopeForNode / getDeclaredVariablesFromScopeManager
  // / markVariableAsUsedInScopeChain) live in `source-code-helpers.ts`
  // as pure functions. The SourceCode methods below pass the lazy
  // `getScopeManager()` result into them. Separating these keeps the
  // factory under ~870 LoC and the scope semantics independently
  // testable.

  // ── public methods (object literal, lazy-bound) ──
  const sc: SourceCode = {
    text,
    ast,
    // ESLint sets `isESTree = (ast.type === "Program")` on ESTree-backed
    // SourceCode (eslint/lib/languages/js/source-code/source-code.js:316).
    // Stylistic's `indent` rule (alone among the 97 rules) guards
    // `if (!isESTreeSourceCode(...)) return {}` and would otherwise register
    // zero listeners under rslint. Mirror ESLint's exact predicate.
    isESTree: ast.type === 'Program',
    get lines(): string[] {
      // ESLint splits on ALL ECMAScript line terminators (LF, CR, CRLF,
      // U+2028, U+2029) — see `LINE_TERMINATOR_RE`. Splitting on `\n`
      // only would miss legacy CR-terminated files and the Unicode
      // separators, leaving the array shorter than the file actually has.
      // Cached: ESLint v10 computes this once per SourceCode; rules
      // read `sourceCode.lines` many times across line/column work.
      if (_lines == null) _lines = text.split(LINE_TERMINATOR_RE);
      return _lines;
    },
    hasBOM,
    get scopeManager(): unknown {
      return getScopeManager();
    },
    // ESLint's `SourceCode#tokensAndComments`: the code-token stream merged
    // with comments, sorted by `range[0]`. Reuses the lazy/cached `streamFor`
    // merge (same array `getTokens(..., {includeComments:true})` uses).
    get tokensAndComments(): readonly Token[] {
      return fullStreamFor(true);
    },
    // Share canonical language traversal metadata with plugin queries.
    visitorKeys: RUNNER_VISITOR_KEYS,
    parserServices: {},

    getText(node?: ESTreeNode, beforeCount = 0, afterCount = 0): string {
      if (!node) return text;
      const start = Math.max(0, node.range[0] - beforeCount);
      const end = Math.min(text.length, node.range[1] + afterCount);
      return text.slice(start, end);
    },
    getLines(): string[] {
      if (_lines == null) _lines = text.split(LINE_TERMINATOR_RE);
      return _lines;
    },
    getLocFromIndex(i: number): LocPosition {
      // Loud validation, matching ESLint v10 `SourceCode#getLocFromIndex`
      // (and the sibling `getIndexFromLoc` below): TypeError on a
      // non-number index, RangeError when out of `[0, text.length]`.
      // Without it a stale / NaN / out-of-bounds index from a buggy
      // rule produced a plausible-looking-but-wrong `{line, column}`
      // and a garbage diagnostic position with no signal.
      if (typeof i !== 'number') {
        throw new TypeError('Expected `index` to be a number.');
      }
      if (i < 0 || i > text.length) {
        throw new RangeError(
          `Index out of range (requested index ${i}, but source text has length ${text.length}).`,
        );
      }
      return offsetToLineColumn(i, getLso());
    },
    getIndexFromLoc(loc: LocPosition): number {
      // ESLint v10 `SourceCode#getIndexFromLoc` validates loc shape AND
      // bounds, throwing TypeError on a malformed argument and
      // RangeError on out-of-range positions. Earlier the runner
      // clamped silently (missing column → 0, line>EOF → text.length,
      // negative column → 0), which masked plugin bugs — a rule that
      // accidentally computed a stale or NaN position would get a
      // plausible-looking offset back and emit a garbage diagnostic
      // with no signal. Loud failure matches v10 and lets rules
      // surface their bugs immediately.
      if (loc == null || typeof loc !== 'object') {
        throw new TypeError('Expected `loc` to be an object.');
      }
      if (typeof loc.line !== 'number') {
        throw new TypeError('Expected `loc.line` to be a number.');
      }
      if (typeof loc.column !== 'number') {
        throw new TypeError('Expected `loc.column` to be a number.');
      }
      const lso = getLso();
      if (loc.line < 1 || loc.line > lso.length) {
        throw new RangeError(
          `Line number out of range (line ${loc.line} requested). Total lines: ${lso.length}`,
        );
      }
      if (loc.column < 0) {
        throw new RangeError(
          `Column number out of range (column ${loc.column} requested).`,
        );
      }
      const lineStart = lso[loc.line - 1];
      // ESLint v10 bounds distinguish the FINAL line from earlier lines.
      // A column may point AT the one-past-last character of the final
      // line (an insertion point at EOF). On any EARLIER line the line
      // terminator is NOT an addressable column — the max valid column
      // lands just before it. `lso[loc.line]` is the start of the next
      // line (one PAST this line's terminator), so the final line uses
      // `>` and every earlier line uses `>=` against it. Pre-fix this
      // used `>` for all lines, so a column pointing at a non-final
      // line's `\n` was wrongly accepted (returned the terminator's
      // offset) where ESLint throws RangeError.
      const isLastLine = loc.line === lso.length;
      const lineEnd = isLastLine ? text.length : lso[loc.line];
      const positionIndex = lineStart + loc.column;
      if (isLastLine ? positionIndex > lineEnd : positionIndex >= lineEnd) {
        throw new RangeError(
          `Column number out of range (column ${loc.column} requested for line ${loc.line}).`,
        );
      }
      return positionIndex;
    },
    getRange(node: ESTreeNode): [number, number] {
      return node.range;
    },
    getLoc(node: ESTreeNode): SourceLocation {
      return node.loc;
    },
    getAncestors(node: ESTreeNode): ESTreeNode[] {
      if (node == null) {
        throw new TypeError('Missing required argument: node.');
      }
      const out: ESTreeNode[] = [];
      for (let p = node.parent; p; p = p.parent) {
        out.push(p);
      }
      return out.reverse();
    },
    getNodeByRangeIndex(index: number): ESTreeNode | null {
      if (!(ast.range[0] <= index && index < ast.range[1])) {
        return null;
      }
      let cur: ESTreeNode = ast;
      while (true) {
        // Mirror the main visitor's child enumeration: consult
        // `RUNNER_VISITOR_KEYS[cur.type]` first (O(1)) and fall back to
        // `getVisitorKeys(cur)` for synthetic / nonstandard node types.
        // Descend into the FIRST containing child in forward visitor order:
        // ESLint's `Traverser.traverse` skips non-containing subtrees and
        // calls `this.break()` in `leave(node)` when `node === result`,
        // stopping immediately upon leaving the first deepest containing
        // descendant without visiting later overlapping siblings (such as
        // `Property.value` after `Property.key` in shorthand destructuring).
        const keys = RUNNER_VISITOR_KEYS[cur.type] ?? getVisitorKeys(cur);
        let next: ESTreeNode | null = null;
        for (let i = 0; i < keys.length; i++) {
          const v = cur[keys[i]];
          if (!v || typeof v !== 'object') continue;
          if (Array.isArray(v)) {
            const len = v.length;
            if (len === 0) continue;
            if (
              len >= MONOTONIC_CHILD_ARRAY_MIN_LEN &&
              isMonotonicNodeArray(v)
            ) {
              if (
                index < (v[0] as ESTreeNode).range[0] ||
                index >= (v[len - 1] as ESTreeNode).range[1]
              ) {
                continue;
              }
              let lo = 0;
              let hi = len - 1;
              while (lo <= hi) {
                const mid = (lo + hi) >>> 1;
                const candidate = v[mid] as ESTreeNode;
                const r = candidate.range;
                if (index < r[0]) {
                  hi = mid - 1;
                } else if (index >= r[1]) {
                  lo = mid + 1;
                } else {
                  next = candidate;
                  break;
                }
              }
            } else {
              for (let j = 0; j < len; j++) {
                const c = v[j] as ESTreeNode | null | undefined;
                if (
                  c &&
                  typeof c === 'object' &&
                  typeof c.type === 'string' &&
                  c.type.length > 0 &&
                  c.range[0] <= index &&
                  index < c.range[1]
                ) {
                  next = c;
                  break;
                }
              }
            }
          } else if (
            typeof (v as ESTreeNode).type === 'string' &&
            (v as ESTreeNode).type.length > 0 &&
            (v as ESTreeNode).range[0] <= index &&
            index < (v as ESTreeNode).range[1]
          ) {
            next = v as ESTreeNode;
          }
          if (next !== null) break;
        }
        if (next === null) return cur;
        cur = next;
      }
    },

    // ── tokens ──
    // Singular getters honor ESLint's full options shape:
    //   number → `skip` (skip N matches, return next match)
    //   Function → filter (no skip)
    //   Object → `{ skip?, filter?, includeComments? }`
    // `includeComments: true` injects block / line comments into the
    // stream so they appear as candidates in the same scan.
    getTokenBefore(node, opts) {
      const { skip, filter, includeComments } = normalizeSkipOpts(opts);
      const stream = streamFor(includeComments);
      const targetStart = node.range[0];
      // Binary-search the first token starting at/after `targetStart`;
      // the backward scan starts just before it. Only a token that
      // CONTAINS `targetStart` can still trip the range guard below.
      const idxAfter = stream.indexAtOrAfter(targetStart);
      let skipped = 0;
      for (
        let i = idxAfter < 0 ? stream.length - 1 : idxAfter - 1;
        i >= 0;
        i--
      ) {
        if (stream.endAt(i) > targetStart) continue;
        const t = stream.at(i);
        if (filter && !filter(t)) continue;
        if (skipped < skip) {
          skipped++;
          continue;
        }
        return t;
      }
      return null;
    },
    getTokenAfter(node, opts) {
      const { skip, filter, includeComments } = normalizeSkipOpts(opts);
      const stream = streamFor(includeComments);
      const targetEnd = node.range[1];
      // Binary search guarantees every token from `start` on has
      // `range[0] >= targetEnd`, so no per-token range guard is needed.
      const start = stream.indexAtOrAfter(targetEnd);
      if (start < 0) return null;
      let skipped = 0;
      for (let i = start; i < stream.length; i++) {
        const t = stream.at(i);
        if (filter && !filter(t)) continue;
        if (skipped < skip) {
          skipped++;
          continue;
        }
        return t;
      }
      return null;
    },
    getFirstToken(node, opts) {
      const { skip, filter, includeComments } = normalizeSkipOpts(opts);
      const stream = streamFor(includeComments);
      const nodeEnd = node.range[1];
      // Binary search to the first token starting inside the node's
      // range; from there every token has `range[0] >= node.range[0]`.
      const start = stream.indexAtOrAfter(node.range[0]);
      if (start < 0) return null;
      let skipped = 0;
      for (let i = start; i < stream.length; i++) {
        if (stream.endAt(i) > nodeEnd) break;
        const t = stream.at(i);
        if (filter && !filter(t)) continue;
        if (skipped < skip) {
          skipped++;
          continue;
        }
        return t;
      }
      return null;
    },
    getLastToken(node, opts) {
      const { skip, filter, includeComments } = normalizeSkipOpts(opts);
      const stream = streamFor(includeComments);
      const nodeStart = node.range[0];
      const nodeEnd = node.range[1];
      // Binary-search the first token starting at/after the node's end;
      // the backward scan starts just before it. Only a token that
      // straddles `node.range[1]` can still trip the range guard below.
      const idxAfter = stream.indexAtOrAfter(nodeEnd);
      let skipped = 0;
      for (
        let i = idxAfter < 0 ? stream.length - 1 : idxAfter - 1;
        i >= 0;
        i--
      ) {
        if (stream.endAt(i) > nodeEnd) continue;
        if (stream.startAt(i) < nodeStart) break;
        const t = stream.at(i);
        if (filter && !filter(t)) continue;
        if (skipped < skip) {
          skipped++;
          continue;
        }
        return t;
      }
      return null;
    },
    getTokens(node, opts, afterCount) {
      // ESLint v10's `sourceCode.getTokens(node, { includeComments })`
      // honors `includeComments` to splice comment tokens into the
      // returned stream.
      const { filter, includeComments, padding } = normalizeFilterOpts(opts);
      // Numeric form `getTokens(node, beforeCount, afterCount)`: ESLint
      // routes this through a `PaddedTokenCursor` over the CODE tokens —
      // `beforeCount` tokens before the node range + `afterCount` after,
      // clamped to the token array. Slice directly from the sparse code
      // token stream without materializing the entire file's tokens/comments.
      if (
        padding != null ||
        (opts === undefined && typeof afterCount === 'number')
      ) {
        return paddedTokenSlice(
          codeStream,
          node.range[0],
          node.range[1],
          padding ?? 0,
          (afterCount ?? 0) | 0,
        );
      }
      const stream = streamFor(includeComments);
      const out: Token[] = [];
      const nodeEnd = node.range[1];
      // Binary search to the node's start; stop once tokens begin at/after
      // the node's end (no non-empty token starting there can be contained).
      const start = stream.indexAtOrAfter(node.range[0]);
      if (start < 0) return out;
      for (let i = start; i < stream.length; i++) {
        if (stream.startAt(i) >= nodeEnd) break;
        if (stream.endAt(i) <= nodeEnd) {
          const t = stream.at(i);
          if (!filter || filter(t)) out.push(t);
        }
      }
      return out;
    },
    getTokensBetween(left, right, opts) {
      const { filter, includeComments, padding } = normalizeFilterOpts(opts);
      // Numeric form `getTokensBetween(left, right, padding)`: ESLint's
      // `PaddedTokenCursor` uses `padding` for BOTH before and after,
      // expanding the between-range slice by that many CODE tokens on
      // each side. (before === after === padding.)
      if (padding != null) {
        return paddedTokenSlice(
          codeStream,
          left.range[1],
          right.range[0],
          padding,
          padding,
        );
      }
      const stream = streamFor(includeComments);
      const out: Token[] = [];
      const rightStart = right.range[0];
      const start = stream.indexAtOrAfter(left.range[1]);
      if (start < 0) return out;
      for (let i = start; i < stream.length; i++) {
        if (stream.startAt(i) >= rightStart) break;
        if (stream.endAt(i) <= rightStart) {
          const t = stream.at(i);
          if (!filter || filter(t)) out.push(t);
        }
      }
      return out;
    },
    // ESLint v10 between-pair singular/plural getters. Implementations
    // delegate to the existing stream + normalize helpers used by
    // getFirstToken / getFirstTokens / getLastToken / getLastTokens so
    // skip / count / filter / includeComments semantics match exactly.
    getFirstTokenBetween(left, right, opts) {
      const { skip, filter, includeComments } = normalizeSkipOpts(opts);
      const leftEnd = left.range[1];
      const rightStart = right.range[0];
      if (leftEnd > rightStart) return null;
      const stream = streamFor(includeComments);
      const start = stream.indexAtOrAfter(leftEnd);
      if (start < 0) return null;
      let skipped = 0;
      for (let i = start; i < stream.length; i++) {
        if (stream.endAt(i) > rightStart) break;
        const t = stream.at(i);
        if (filter && !filter(t)) continue;
        if (skipped < skip) {
          skipped++;
          continue;
        }
        return t;
      }
      return null;
    },
    getFirstTokensBetween(left, right, opts) {
      const { count, filter, includeComments } = normalizeCountOpts(opts);
      const out: Token[] = [];
      const leftEnd = left.range[1];
      const rightStart = right.range[0];
      if (count <= 0 || leftEnd > rightStart) return out;
      const stream = streamFor(includeComments);
      const start = stream.indexAtOrAfter(leftEnd);
      if (start < 0) return out;
      for (let i = start; i < stream.length; i++) {
        if (stream.endAt(i) > rightStart) break;
        const t = stream.at(i);
        if (filter && !filter(t)) continue;
        out.push(t);
        if (out.length >= count) break;
      }
      return out;
    },
    getLastTokenBetween(left, right, opts) {
      const { skip, filter, includeComments } = normalizeSkipOpts(opts);
      const leftEnd = left.range[1];
      const rightStart = right.range[0];
      if (leftEnd > rightStart) return null;
      const stream = streamFor(includeComments);
      const idxAfter = stream.indexAtOrAfter(rightStart);
      let skipped = 0;
      for (
        let i = idxAfter < 0 ? stream.length - 1 : idxAfter - 1;
        i >= 0;
        i--
      ) {
        if (stream.endAt(i) > rightStart) continue;
        if (stream.startAt(i) < leftEnd) break;
        const t = stream.at(i);
        if (filter && !filter(t)) continue;
        if (skipped < skip) {
          skipped++;
          continue;
        }
        return t;
      }
      return null;
    },
    getLastTokensBetween(left, right, opts) {
      const { count, filter, includeComments } = normalizeCountOpts(opts);
      const out: Token[] = [];
      const leftEnd = left.range[1];
      const rightStart = right.range[0];
      if (count <= 0 || leftEnd > rightStart) return out;
      const stream = streamFor(includeComments);
      const idxAfter = stream.indexAtOrAfter(rightStart);
      for (
        let i = idxAfter < 0 ? stream.length - 1 : idxAfter - 1;
        i >= 0;
        i--
      ) {
        if (stream.endAt(i) > rightStart) continue;
        if (stream.startAt(i) < leftEnd) break;
        const t = stream.at(i);
        if (filter && !filter(t)) continue;
        out.push(t);
        if (out.length >= count) break;
      }
      return out.reverse();
    },
    getFirstTokens(node, opts) {
      const { count, filter, includeComments } = normalizeCountOpts(opts);
      const out: Token[] = [];
      if (count <= 0) return out;
      const stream = streamFor(includeComments);
      const nodeEnd = node.range[1];
      const start = stream.indexAtOrAfter(node.range[0]);
      if (start < 0) return out;
      for (let i = start; i < stream.length; i++) {
        if (stream.endAt(i) > nodeEnd) break;
        const t = stream.at(i);
        if (filter && !filter(t)) continue;
        out.push(t);
        if (out.length >= count) break;
      }
      return out;
    },
    getLastTokens(node, opts) {
      const { count, filter, includeComments } = normalizeCountOpts(opts);
      const out: Token[] = [];
      if (count <= 0) return out;
      const stream = streamFor(includeComments);
      const nodeStart = node.range[0];
      const nodeEnd = node.range[1];
      const idxAfter = stream.indexAtOrAfter(nodeEnd);
      for (
        let i = idxAfter < 0 ? stream.length - 1 : idxAfter - 1;
        i >= 0;
        i--
      ) {
        if (stream.endAt(i) > nodeEnd) continue;
        if (stream.startAt(i) < nodeStart) break;
        const t = stream.at(i);
        if (filter && !filter(t)) continue;
        out.push(t);
        if (out.length >= count) break;
      }
      return out.reverse();
    },
    getTokensBefore(node, opts) {
      const { count, filter, includeComments } = normalizeCountOpts(opts);
      const out: Token[] = [];
      if (count <= 0) return out;
      const stream = streamFor(includeComments);
      const targetStart = node.range[0];
      const idxAfter = stream.indexAtOrAfter(targetStart);
      for (
        let i = idxAfter < 0 ? stream.length - 1 : idxAfter - 1;
        i >= 0;
        i--
      ) {
        if (stream.endAt(i) > targetStart) continue;
        const t = stream.at(i);
        if (filter && !filter(t)) continue;
        out.push(t);
        if (out.length >= count) break;
      }
      return out.reverse();
    },
    getTokensAfter(node, opts) {
      const { count, filter, includeComments } = normalizeCountOpts(opts);
      const out: Token[] = [];
      if (count <= 0) return out;
      const stream = streamFor(includeComments);
      const start = stream.indexAtOrAfter(node.range[1]);
      if (start < 0) return out;
      for (let i = start; i < stream.length; i++) {
        const t = stream.at(i);
        if (filter && !filter(t)) continue;
        out.push(t);
        if (out.length >= count) break;
      }
      return out;
    },
    getTokenByRangeStart(start, opts) {
      // ESLint v10 honors `{ includeComments: true }` so callers can
      // find a comment that begins at a specific offset.
      const stream = streamFor(opts?.includeComments === true);
      const idx = stream.indexAtOrAfter(start);
      if (idx < 0 || stream.startAt(idx) !== start) return null;
      return stream.at(idx);
    },

    // ── comments ──
    //
    // ESLint semantics for getCommentsBefore/After return ONLY the
    // comments that sit between the node and the nearest neighbouring
    // CODE token — not every comment that appears earlier / later in
    // the file. We previously filtered solely by offset (`c.range[1]
    // <= node.range[0]`), which accidentally returned every preceding
    // comment in the file. Verified against ESLint's behavior on a
    // multi-statement fixture: rslint had returned 1+ extra comments.
    //
    // The fix walks the code-token stream once to find the
    // immediately-prior/-next CODE token and then bounds the comment
    // filter by the gap between that token and the node.
    //
    // All three getters below binary-search `comments` (sorted by
    // `range[0]`, like the token stream) to the first candidate and then
    // walk forward only across the comments that can still fall inside
    // the bound. A `comments.filter(...)` here scanned the WHOLE file's
    // comment array per call, so a rule asking for the comments before
    // every declaration (`local/jsdoc-format` in the TypeScript repo, any
    // JSDoc-driven rule) was quadratic in a JSDoc-heavy file.
    getCommentsBefore(node) {
      const comments = ensureComments();
      // tokens are sorted by range[0]. The nearest code token *before*
      // `node` sits at index `spanIndexStartingAtOrAfter(node.range[0]) - 1`
      // (or the last token if no token starts at/after node).
      let prevTokenEnd = 0;
      const idxAfter = tokenIndexAtOrAfter(node.range[0]);
      const prevIdx = idxAfter < 0 ? tokenCount() - 1 : idxAfter - 1;
      if (prevIdx >= 0) prevTokenEnd = tokenEnd(prevIdx);
      const out: Comment[] = [];
      const start = spanIndexStartingAtOrAfter(comments, prevTokenEnd);
      if (start < 0) return out;
      for (let i = start; i < comments.length; i++) {
        const c = comments[i];
        // Comments are non-empty and non-overlapping, so once one starts
        // at/after the node there is no later comment that still ends
        // at/before it.
        if (c.range[0] >= node.range[0]) break;
        if (c.range[1] <= node.range[0]) out.push(c);
      }
      return out;
    },
    getCommentsAfter(node) {
      const comments = ensureComments();
      // First code token whose start >= node.range[1] — binary search.
      const idx = tokenIndexAtOrAfter(node.range[1]);
      const nextTokenStart = idx < 0 ? text.length : tokenStart(idx);
      const out: Comment[] = [];
      const start = spanIndexStartingAtOrAfter(comments, node.range[1]);
      if (start < 0) return out;
      for (let i = start; i < comments.length; i++) {
        const c = comments[i];
        if (c.range[0] >= nextTokenStart) break;
        if (c.range[1] <= nextTokenStart) out.push(c);
      }
      return out;
    },
    getCommentsInside(node) {
      const comments = ensureComments();
      const out: Comment[] = [];
      const start = spanIndexStartingAtOrAfter(comments, node.range[0]);
      if (start < 0) return out;
      for (let i = start; i < comments.length; i++) {
        const c = comments[i];
        if (c.range[0] >= node.range[1]) break;
        if (c.range[1] <= node.range[1]) out.push(c);
      }
      return out;
    },
    getAllComments() {
      // Cheap path when `parsedComments` was provided at construction —
      // skips full text tokenize. See `ensureComments` for the fallback.
      return ensureComments().slice();
    },

    // ── spacing ──
    commentsExistBetween(left, right) {
      // comments are sorted by range[0]. Binary search to the first
      // candidate, then O(1) check that it ends before `right`.
      return hasCommentBetweenRaw(left.range[1], right.range[0]);
    },
    isSpaceBetween(left, right) {
      // ESLint semantics: returns true iff there is ACTUAL WHITESPACE
      // between the two nodes/tokens. Comments do NOT count as space —
      // a node touching a comment touching another node is "no space".
      //
      // Algorithm (mirrors ESLint's `SourceCode#isSpaceBetween` in
      // `lib/languages/js/source-code/source-code.js`):
      //
      //   1. Overlapping spans → false (nested, can't have space)
      //   2. Locate the last code token of `startNode` and first code token
      //      of `endNode` directly via sparse indices (without allocating
      //      options objects or materializing Token instances):
      //      - If their boundaries touch (`startEnd === endStart`), no
      //        whitespace can exist → O(1) false.
      //      - If they are directly adjacent code tokens with no comment
      //        between them, the non-empty gap is pure whitespace → O(1) true.
      //   3. Otherwise walk the tokens-AND-comments stream from `startAnchor`
      //      to `endAnchor`. A gap between any two adjacent stream entries
      //      (`prevEnd !== nextStart`) proves there is whitespace.
      if (!(
        left.range[1] <= right.range[0] || right.range[1] <= left.range[0]
      )) {
        return false;
      }
      let startNode: ESTreeNode;
      let endNode: ESTreeNode;
      if (left.range[1] <= right.range[0]) {
        startNode = left;
        endNode = right;
      } else {
        startNode = right;
        endNode = left;
      }

      // Resolve last code token inside `startNode` and first code token inside
      // `endNode` directly from sparse token columns (falling back to the node
      // itself, e.g. when the caller passed a Comment or synthetic token).
      let lastIdx = -1;
      let startStart = startNode.range[0];
      let startEnd = startNode.range[1];
      const codeLen = tokenCount();
      if (codeLen > 0) {
        const idxAfter = tokenIndexAtOrAfter(startEnd);
        for (let k = idxAfter < 0 ? codeLen - 1 : idxAfter - 1; k >= 0; k--) {
          if (tokenEnd(k) > startEnd) continue;
          if (tokenStart(k) < startStart) break;
          lastIdx = k;
          startStart = tokenStart(k);
          startEnd = tokenEnd(k);
          break;
        }
      }

      let firstIdx = -1;
      let endStart = endNode.range[0];
      const endEnd = endNode.range[1];
      if (codeLen > 0) {
        const idx = tokenIndexAtOrAfter(endStart);
        if (idx >= 0 && tokenEnd(idx) <= endEnd) {
          firstIdx = idx;
          endStart = tokenStart(idx);
        }
      }

      // Fast exit 1: touching boundaries cannot contain whitespace.
      if (startEnd === endStart) return false;

      // Fast exit 2: directly adjacent code tokens with no intervening comment
      // have only whitespace in `(startEnd, endStart)`.
      if (
        lastIdx >= 0 &&
        firstIdx === lastIdx + 1 &&
        !hasCommentBetweenRaw(startEnd, endStart)
      ) {
        return true;
      }

      const stream = streamFor(true);
      let i = stream.indexAtOrAfter(startStart);
      if (
        i < 0 ||
        stream.startAt(i) !== startStart ||
        stream.endAt(i) !== startEnd
      ) {
        // Fallback: if the anchor isn't a tokenizer-emitted entry (e.g. a
        // caller-built synthetic token), binary-search to the last stream entry
        // whose start < anchor.end.
        const after = stream.indexAtOrAfter(startEnd);
        i = after < 0 ? stream.length - 1 : after - 1;
        if (i < 0) i = 0;
      }
      const streamLen = stream.length;
      while (i + 1 < streamLen) {
        if (stream.startAt(i) >= endStart) break;
        if (stream.endAt(i) !== stream.startAt(i + 1)) return true;
        i++;
        if (stream.startAt(i) >= endStart) break;
      }
      return false;
    },

    // ── scope ──
    getScope(node?: ESTreeNode) {
      // ESLint v10 throws on no-arg `sourceCode.getScope()` — see
      // `lib/languages/js/source-code/source-code.js`.
      if (node == null) {
        throw new TypeError('Missing required argument: node.');
      }
      if (_scopeCache !== null) {
        const cached = _scopeCache.get(node);
        if (cached !== undefined) return cached;
      }
      const scope = getScopeForNode(getScopeManager(), node);
      if (scope !== null) {
        (_scopeCache ??= new WeakMap()).set(node, scope);
      }
      return scope;
    },
    getDeclaredVariables(node: ESTreeNode) {
      return getDeclaredVariablesFromScopeManager(getScopeManager(), node);
    },
    markVariableAsUsed(name: string, node?: ESTreeNode) {
      return markVariableAsUsedInScopeChain(getScopeManager(), ast, name, node);
    },
    isGlobalReference(node: ESTreeNode): boolean {
      // Mirrors ESLint's `lib/languages/js/source-code/source-code.js`
      // `isGlobalReference`: returns true iff `node` is an Identifier
      // that resolves to a variable in the program's global scope
      // whose name has no in-source definition (i.e. a "leaked-in"
      // global from `languageOptions.globals` or the host).
      if (node == null) {
        throw new TypeError('sourceCode.isGlobalReference: node is required');
      }
      if ((node as { type?: string }).type !== 'Identifier') return false;
      const sm = getScopeManager() as {
        scopes?: Array<{
          set?: Map<
            string,
            { defs: unknown[]; references: Array<{ identifier: unknown }> }
          >;
        }>;
      } | null;
      const globalScope = sm?.scopes?.[0];
      if (!globalScope?.set) return false;
      const name = (node as { name?: string }).name;
      if (typeof name !== 'string') return false;
      const variable = globalScope.set.get(name);
      // ESLint: a variable with any in-source definition is NOT a
      // "global reference" — it's a locally-shadowing binding.
      if (
        !variable ||
        variable.defs.length > 0 ||
        variable.references.length === 0
      ) {
        return false;
      }
      const refs = variable.references;
      let cached = _globalRefCache?.get(variable);
      if (
        cached === undefined ||
        cached.refs !== refs ||
        refs.length < cached.count
      ) {
        const set = new WeakSet<ESTreeNode>();
        for (let i = 0; i < refs.length; i++) {
          const id = refs[i].identifier;
          if (id && typeof id === 'object') {
            set.add(id as ESTreeNode);
          }
        }
        cached = { refs, count: refs.length, set };
        (_globalRefCache ??= new WeakMap()).set(variable, cached);
      } else if (refs.length > cached.count) {
        for (let i = cached.count; i < refs.length; i++) {
          const id = refs[i].identifier;
          if (id && typeof id === 'object') {
            cached.set.add(id as ESTreeNode);
          }
        }
        cached.count = refs.length;
      }
      return cached.set.has(node);
    },

    // ── inline config ──
    getInlineConfigNodes() {
      // Single-sourced with `getDisableDirectives` and `applyDisableDirectives`
      // via `ensureParsedInlineDirectives` (uses `@eslint/plugin-kit` once per
      // file for full Unicode whitespace, skips Shebang, and restricts Line
      // comments to line-scoped disable directives, matching ESLint v10).
      if (_inlineConfigNodes != null) return _inlineConfigNodes;
      const entries = ensureParsedInlineDirectives();
      if (entries.length === 0) {
        _inlineConfigNodes = [];
        return _inlineConfigNodes;
      }
      const comments = ensureComments();
      _inlineConfigNodes = entries.map((entry) => comments[entry.commentIndex]);
      return _inlineConfigNodes;
    },

    /**
     * Mirrors ESLint v10's `SourceCode.getDisableDirectives()`. Reuses the
     * per-file parsed inline directive cache and collects parse problems
     * (e.g. multi-line `*-disable-line`). Cached on first call.
     */
    getDisableDirectives() {
      if (_disableDirectives != null) return _disableDirectives;
      const problems: Array<{
        ruleId: null;
        message: string;
        loc: { start: LocPosition; end: LocPosition };
      }> = [];
      const directives: DisableDirective[] = [];
      const entries = ensureParsedInlineDirectives();
      const comments = entries.length > 0 ? ensureComments() : [];

      for (const { commentIndex, parsed, startLine, endLine } of entries) {
        if (parsed.disableKind === null) continue;
        const comment = comments[commentIndex];

        if (parsed.disableKind === 'disable-line' && startLine !== endLine) {
          problems.push({
            ruleId: null,
            message: `${parsed.label} comment should not span multiple lines.`,
            loc: comment.loc,
          });
          continue;
        }

        directives.push({
          type: parsed.disableKind,
          node: comment,
          value: parsed.value,
          justification: parsed.justification,
        });
      }

      _disableDirectives = { problems, directives };
      return _disableDirectives;
    },
  };

  engineDisableDirectivesProviders.set(sc, () => {
    if (_engineDisableDirectives != null) return _engineDisableDirectives;
    const directives: EngineDisableDirective[] = [];
    for (const {
      parsed,
      startLine,
      startColumn,
      endLine,
    } of ensureParsedInlineDirectives()) {
      if (parsed.disableKind === null) continue;
      if (parsed.disableKind === 'disable-line' && startLine !== endLine) {
        continue;
      }
      directives.push({
        type: parsed.disableKind,
        value: parsed.value,
        startLine,
        startColumn,
        endLine,
      });
    }
    _engineDisableDirectives = directives;
    return _engineDisableDirectives;
  });

  engineInlineScopeConfigProviders.set(sc, () => {
    if (_engineInlineScopeConfig != null) return _engineInlineScopeConfig;
    const entries = ensureParsedInlineDirectives();
    let inlineGlobals: Record<
      string,
      { value: InlineGlobalEntry['value']; comments: Comment[] }
    > | null = null;
    let exportedVariables: Set<string> | null = null;
    let comments: Comment[] | null = null;
    for (const { commentIndex, parsed } of entries) {
      if (parsed.label === 'global' || parsed.label === 'globals') {
        comments ??= ensureComments();
        const comment = comments[commentIndex];
        const parsedGlobals = parseGlobalComment(parsed.value);
        for (const [name, rawSetting] of Object.entries(parsedGlobals)) {
          const mode = normalizeGlobalAccess(rawSetting);
          if (mode == null) continue;
          if (inlineGlobals === null) {
            inlineGlobals = Object.create(null) as Record<
              string,
              { value: InlineGlobalEntry['value']; comments: Comment[] }
            >;
          }
          const existing = inlineGlobals[name];
          if (existing) {
            existing.comments.push(comment);
            existing.value = mode;
          } else {
            inlineGlobals[name] = { value: mode, comments: [comment] };
          }
        }
      } else if (parsed.label === 'exported') {
        const names = parseExportedComment(parsed.value);
        if (names.length > 0) {
          exportedVariables ??= new Set<string>();
          for (const name of names) {
            exportedVariables.add(name);
          }
        }
      }
    }
    _engineInlineScopeConfig = {
      inlineGlobals: inlineGlobals ?? undefined,
      exportedVariables: exportedVariables ?? undefined,
    };
    return _engineInlineScopeConfig;
  });

  return sc;
}
