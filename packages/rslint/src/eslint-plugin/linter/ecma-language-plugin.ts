/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/**
 * EcmaLanguagePlugin: the full per-file lint pipeline for JS/JSX/TS/TSX
 * files. Wires together (in dependency order):
 *
 *   plugin-loader     — loaded once at Worker init
 *   frame             — per-file
 *   scope-factory     — per-file lazy
 *   options-defaults  — per-rule per-file (inside context)
 *   context           — per-rule per-file
 *   SourceCode        — token/scope APIs with lazy resources
 *   listener-merge    — per-file
 *   fixer             — per-rule per-file (inside context)
 *   suggestions       — gated by suggestionsMode (inside context)
 *
 * Designed to be called from a Worker thread. Stateless across files
 * except for the loaded-plugins cache, which is shared per Worker.
 *
 * Errors are surfaced via the result object's `parseError` and
 * `ruleErrors` fields rather than thrown — a single broken file must
 * not abort the batch.
 *
 * Syntax diagnostics are owned by the Go Program. `parseError` is retained
 * as the result field for invalid frame input or abnormal worker failure.
 */

import { isUint8Array } from 'node:util/types';
import { getNativeBinding } from '../../native/binding.js';
import type { PluginFileTypeServices } from '../plugin/type-service-protocol.js';
import type { PluginFileScope } from '../plugin/plugin-lint-protocol.js';
import type { SharedBytes } from '../../native/types.js';
import {
  decodeFrame,
  FrameCancelled,
  checkFrameCancellation,
  getFrameTokenCommentSource,
  releaseFrameNodes,
  type LazyTokenCommentSource,
} from '../../languages/js/frame.js';
import type { ESTreeNode } from '../../languages/js/types.js';
import { createUtf16ToByteMapper } from '../../languages/js/positions.js';
import {
  applyDeclaredGlobals,
  makeScopeManagerFactory,
} from '../../languages/js/scope-factory.js';
import { mergeListeners, visit } from './listener-merge.js';
import { isPlainJson } from './options-defaults.js';
import {
  createRuleContext,
  type LanguageOptions,
  type ListenerFn,
  type RuleContext,
} from './context.js';
import {
  createSourceCode,
  getEngineDisableDirectives,
  getEngineInlineScopeConfig,
  type SourceCodeBuildInput,
} from '../source-code/source-code.js';
import {
  takeFixParts,
  type Diagnostic,
  type DiagnosticFix,
  type FixTextPart,
  type SuggestionsMode,
} from './diagnostic-builder.js';
import type { LoadedPlugins } from '../plugin/plugin-loader.js';
import type { Fix } from './fixer.js';
import { applyDisableDirectives } from './apply-disable-directives.js';

// Unicode matching treats a valid surrogate pair as one non-surrogate scalar.
const UNPAIRED_SURROGATE = /[\uD800-\uDFFF]/gu;

/**
 * Per-file rule resolution. The worker has already picked the right
 * `LoadedPlugins` for this file (via `configKey` → per-config map);
 * `lintFile` only consults that selected set's `rules` lookup.
 *
 * Returning `null` means "rule not found" — Go's plugin-lint dispatcher
 * surfaces that as a `ruleErrors` entry. Same prefix can appear under
 * multiple configs in a monorepo, but each config has its own
 * `LoadedPlugins`, so there are no cross-config collisions here.
 */
function resolveRule(ruleName: string, loadedPlugins: LoadedPlugins): unknown {
  return loadedPlugins.rules.get(ruleName) ?? null;
}

// ─── Public types ────────────────────────────────────────────────────

/** Per-rule configuration as it reaches the Worker. Already filtered to enabled rules; severity is reattached Go-side. */
export interface RuleConfig {
  /** Rule options — typically [optionsObject] or [], pre-schema-defaults. */
  options: readonly unknown[];
  /**
   * `rule.meta` is opaque to the runner except for:
   *   - schema      → applyOptionDefaults
   *   - messages    → context.report messageId lookup
   *   - fixable     → currently informational only; collectFixes gating is
   *                   done at the lintBatch level (internal/linter)
   */
  meta?: {
    schema?: unknown;
    messages?: Record<string, string>;
    fixable?: 'code' | 'whitespace';
    hasSuggestions?: boolean;
  };
}

/** Per-file task carrying final syntax from the Go Program. */
export interface LintFileRequest {
  filePath: string;
  /** Native OS working directory from Go (`PluginGeneration.Cwd`) exposed as `context.cwd`. */
  cwd?: string;
  typeServices?: PluginFileTypeServices;
  /** Pre-resolved scope options projected by Go (`EslintPluginScope`). */
  scope?: PluginFileScope;
  /** Workers materialize ordinary objects from owned bytes after the last native read. */
  frame: Uint8Array | SharedBytes;
  languageOptions?: LanguageOptions;
  /** Merged flat-config `settings` for plugin consumption (e.g. `react.version`). */
  settings?: Record<string, unknown>;
  /** Map of fully-qualified rule name → config. Already enabled-filtered. */
  rules: Record<string, RuleConfig>;
  /**
   * Whether to materialise plugin `descriptor.fix(fixer)` into the
   * diagnostic's `fixes` payload. The runner never APPLIES fixes —
   * application is the caller's job (CLI fix-loop, LSP code-action /
   * fixAll). CLI sets this whenever `--fix` is on; LSP always sets it so
   * Quick Fix / source.fixAll see plugin-rule fixes the same way they
   * see native-rule ones.
   */
  collectFixes: boolean;
  suggestionsMode: SuggestionsMode;
  /**
   * Measure per-rule execution time (create + listener invocations) and
   * report it in the result's `ruleTimes`. Driven by Go's `--timing`;
   * off by default so the per-node hot path pays nothing.
   */
  collectTiming?: boolean;
  /** Optional Int32Array(SharedArrayBuffer) cancel flag, length-1, for per-node Atomics polling. */
  cancelFlag?: Int32Array;
  /**
   * Identity of the rslint config that owns THIS file — the
   * `configDirectory` Go writes into `EslintPluginLintFile.ConfigKey`. The
   * worker uses this to pick the right `LoadedPlugins` from its
   * per-config map (`Map<configDirectory, LoadedPlugins>`).
   *
   * The `lintFile` pipeline never reads this field directly — the
   * worker has already selected `LoadedPlugins` by the time `lintFile`
   * runs. It exists on the request only so the worker dispatcher can
   * route the task before delegating.
   */
  configKey?: string;
}

/** Per-file lint response — one record per LintFileRequest. */
export interface LintFileResult {
  filePath: string;
  diagnostics: Diagnostic[];
  /** Aggregated fixes (sum of diagnostic.fixes for ApplyRuleFixes). For convenience; same data as diagnostics[].fixes. */
  fixes: Fix[];
  /** Aggregated suggestions, same convenience as fixes. */
  suggestionsCount: number;
  /** True iff the visit was cancelled mid-flight (cancelFlag observed). */
  cancelled: boolean;
  /** Set when frame input or worker execution failed; diagnostics is empty in this case. */
  parseError?: string;
  /** Per-rule errors caught during create() / listener execution. */
  ruleErrors?: Array<{ rule: string; message: string }>;
  /**
   * Per-rule execution time in milliseconds (create + listener
   * invocations). Present only when the request set `collectTiming`.
   */
  ruleTimes?: Record<string, number>;
}

/** Per-file fields sent on compact interned worker tasks. */
export type CompactFileLintInput = Omit<
  LintFileRequest,
  'cwd' | 'configKey' | 'rules'
>;
export type LintContextSeed = Pick<LintFileRequest, 'cwd' | 'rules'>;

type RuleDefinitionLike = {
  meta?: RuleConfig['meta'] & { defaultOptions?: readonly unknown[] };
  create?: (ctx: RuleContext) => Record<string, ListenerFn | ListenerFn[]>;
};

type PreparedRuleSlot =
  | {
      readonly kind: 'missing';
      readonly ruleName: string;
    }
  | {
      readonly kind: 'resolved';
      readonly ruleName: string;
      readonly rule: RuleDefinitionLike;
      readonly config: RuleConfig;
      readonly plainUserOptions?: boolean;
    };

/**
 * Pre-resolved rule context state reusable across every file task sharing an
 * interned `(configKey, cwd, rules)` context. Eliminates per-file
 * `Object.entries(rules)`, `LoadedPlugins.rules` lookups, and `process.cwd()`
 * calls, and records when user options are verified plain JSON for fast
 * per-file cloning in `applyOptionDefaults`.
 */
export interface PreparedLintContext {
  readonly cwd: string;
  readonly ruleSlots: readonly PreparedRuleSlot[];
}

export function prepareLintContext(
  seed: LintContextSeed,
  loadedPlugins: LoadedPlugins,
): PreparedLintContext {
  const ruleSlots: PreparedRuleSlot[] = [];
  for (const slot of resolveRuleSlots(seed, loadedPlugins)) {
    if (slot.kind === 'missing') {
      ruleSlots.push(slot);
      continue;
    }
    const userOptions = slot.config.options ?? [];
    ruleSlots.push({
      kind: 'resolved',
      ruleName: slot.ruleName,
      rule: slot.rule,
      config: slot.config,
      plainUserOptions: isPlainJson(userOptions),
    });
  }
  return {
    cwd: seed.cwd || process.cwd(),
    ruleSlots,
  };
}

// Direct JS callers resolve each rule just before create(), preserving option
// getters and plugin lookups. A worker can materialize the same sequence once.
function* resolveRuleSlots(
  seed: LintContextSeed,
  loadedPlugins: LoadedPlugins,
): Generator<PreparedRuleSlot> {
  for (const [ruleName, cfg] of Object.entries(seed.rules)) {
    const rule = resolveRule(ruleName, loadedPlugins);
    if (rule == null) {
      yield { kind: 'missing', ruleName };
    } else {
      yield {
        kind: 'resolved',
        ruleName,
        rule,
        config: cfg,
      };
    }
  }
}

export type LintContext =
  PreparedLintContext | { seed: LintContextSeed; loadedPlugins: LoadedPlugins };

// Worker-local reusable scratch buffer for reading SharedBytes frames from
// native shared memory without allocating a fresh Node Buffer per file.
// `decodeFrame` copies all retained state (decoded JS strings, AST nodes, and
// the single compact token/comment slice) into owned allocations before
// returning, so overwriting this scratch on the next file cannot corrupt
// retained data. Files larger than `SHM_SCRATCH_MAX_RETAIN_BYTES` use a
// one-shot buffer so a giant generated file never pins worker RSS.
const EMPTY_SCRATCH_BYTES = new Uint8Array(0);
const SHM_SCRATCH_INITIAL_BYTES = 64 * 1024;
const SHM_SCRATCH_MAX_RETAIN_BYTES = 2 * 1024 * 1024;
let shmScratch: Uint8Array | undefined;

export function resetShmScratchForTests(): void {
  shmScratch = undefined;
}

function growShmScratch(required: number): Uint8Array {
  let cap = shmScratch ? shmScratch.byteLength : SHM_SCRATCH_INITIAL_BYTES;
  while (cap < required && cap < SHM_SCRATCH_MAX_RETAIN_BYTES) {
    cap *= 2;
  }
  const nextCap = Math.min(
    Math.max(cap, required),
    SHM_SCRATCH_MAX_RETAIN_BYTES,
  );
  shmScratch = new Uint8Array(nextCap);
  return shmScratch;
}

function readSharedFrame(
  frame: SharedBytes,
  cancelFlag?: Int32Array,
): ReturnType<typeof decodeFrame> {
  const binding = getNativeBinding();
  const readBytesInto = binding.readBytesInto;
  if (typeof readBytesInto !== 'function') {
    return decodeFrame(binding.readBytes(frame), cancelFlag);
  }
  const hint =
    typeof frame.length === 'number' &&
    Number.isInteger(frame.length) &&
    frame.length >= 0
      ? frame.length
      : 0;
  let target: Uint8Array;
  if (hint > 0 && hint <= SHM_SCRATCH_MAX_RETAIN_BYTES) {
    target =
      shmScratch && shmScratch.byteLength >= hint
        ? shmScratch
        : growShmScratch(hint);
  } else {
    // Probe with the existing scratch (or empty view) first so an invalid or
    // out-of-bounds SharedBytes with a huge length fails in Rust before any
    // large JS allocation.
    target = shmScratch ?? EMPTY_SCRATCH_BYTES;
  }
  let bytesRead = readBytesInto(frame, target);
  if (bytesRead < 0) {
    const required = -bytesRead;
    checkFrameCancellation(cancelFlag);
    target =
      required <= SHM_SCRATCH_MAX_RETAIN_BYTES
        ? growShmScratch(required)
        : new Uint8Array(required);
    bytesRead = readBytesInto(frame, target);
    if (bytesRead < 0) {
      throw new Error('shared memory read exceeded allocated scratch buffer');
    }
  }
  return decodeFrame(target.subarray(0, bytesRead), cancelFlag);
}

// End the private native-copy stack frame before rule execution starts. A
// block-local Buffer or oversized one-shot Uint8Array in lintFile can remain a
// stack root throughout the visit. Caller-owned inline frames retain their
// existing ownership.
function readFrame(req: CompactFileLintInput): ReturnType<typeof decodeFrame> {
  checkFrameCancellation(req.cancelFlag);
  return isUint8Array(req.frame)
    ? decodeFrame(req.frame, req.cancelFlag)
    : readSharedFrame(req.frame, req.cancelFlag);
}

// Module-level class so prototype getters never capture `lintFileBody`'s V8
// FunctionContext and `SourceCode` never retains `DecodedFrame` / `frame.nodes`.
class LazySourceCodeBuildInput implements SourceCodeBuildInput {
  readonly text: string;
  readonly ast: ESTreeNode;
  readonly scopeManagerFactory: () => unknown;
  readonly lineStarts: readonly number[];
  readonly hasBOM: boolean;
  readonly #tokenComments: LazyTokenCommentSource;

  constructor(
    text: string,
    ast: ESTreeNode,
    scopeManagerFactory: () => unknown,
    lineStarts: readonly number[],
    hasBOM: boolean,
    tokenComments: LazyTokenCommentSource,
  ) {
    this.text = text;
    this.ast = ast;
    this.scopeManagerFactory = scopeManagerFactory;
    this.lineStarts = lineStarts;
    this.hasBOM = hasBOM;
    this.#tokenComments = tokenComments;
  }

  get parsedCommentData(): Uint32Array {
    return this.#tokenComments.commentData;
  }

  get parsedTokens(): {
    types: Uint8Array;
    starts: Uint32Array;
    ends: Uint32Array;
  } {
    return this.#tokenComments.parsedTokens;
  }
}

type ParserServices = object & { readonly program?: unknown };

type ParserOptions = NonNullable<
  LintFileRequest['languageOptions']
>['parserOptions'];

/**
 * Internal state handle attached via WeakMap to worker-owned lazy
 * `parserServices` facades (both `syntaxOnly: true` and typed) so
 * `lintFileWithContext` can release `parsed.nodes` once the file visit
 * completes whenever no rule materialized TS maps or typed services, without
 * adding properties to `parserServices` or mutating frames exposed to
 * arbitrary public `services` callbacks.
 */
export interface LazyTypeServicesTracker {
  readonly materialized: boolean;
}

const lazyTypeServicesTrackers = new WeakMap<object, LazyTypeServicesTracker>();

export function registerLazyTypeServices(
  parserServices: object,
  tracker: LazyTypeServicesTracker,
): void {
  lazyTypeServicesTrackers.set(parserServices, tracker);
}

/**
 * Lint a single file. Stateless — `loadedPlugins` is owned by the
 * Worker; this function does not mutate it.
 *
 * When a `services` factory is provided, it receives the file's
 * `languageOptions.parserOptions` so it can apply per-file syntax-only
 * options at construction time (`TypeServiceFile.parserServicesFactory`
 * forwards them automatically); `lintFile` passes the returned object
 * directly to rules without wrapping or mutating it.
 */
export function lintFile(
  req: LintFileRequest,
  loadedPlugins: LoadedPlugins,
  services?: (
    frame: ReturnType<typeof decodeFrame>,
    parserOptions?: ParserOptions,
  ) => ParserServices,
): LintFileResult {
  return lintFileWithContext(req, { seed: req, loadedPlugins }, services);
}

export function lintFileWithContext(
  fileReq: CompactFileLintInput,
  context: LintContext,
  services?: (
    frame: ReturnType<typeof decodeFrame>,
    parserOptions?: ParserOptions,
  ) => ParserServices,
): LintFileResult {
  const result: LintFileResult = {
    filePath: fileReq.filePath,
    diagnostics: [],
    fixes: [],
    suggestionsCount: 0,
    cancelled: false,
  };

  let parsed: ReturnType<typeof decodeFrame> | undefined;
  let parserServices: ParserServices | undefined;
  try {
    parsed = readFrame(fileReq);
    if (services !== undefined) {
      parserServices = services(parsed, fileReq.languageOptions?.parserOptions);
    } else {
      // Drop the dense flat AST node projection array while `parsed` is
      // strictly private to the linter. Once a public `services` callback
      // receives `parsed`, it may freeze `parsed` or retain custom services
      // referencing `parsed.nodes`, so leave `parsed.nodes` untouched for GC.
      releaseFrameNodes(parsed);
    }
  } catch (err) {
    if (err instanceof FrameCancelled) result.cancelled = true;
    else
      result.parseError = `${parsed ? 'parser services' : 'frame'}: ${(err as Error)?.message ?? String(err)}`;
    return result;
  }

  try {
    return lintFileBody(
      fileReq,
      context,
      parsed,
      parserServices,
      services !== undefined,
      result,
    );
  } catch (err) {
    if (err instanceof FrameCancelled) {
      return {
        filePath: fileReq.filePath,
        diagnostics: [],
        fixes: [],
        suggestionsCount: 0,
        cancelled: true,
      };
    }
    throw err;
  } finally {
    if (parsed !== undefined && parserServices !== undefined) {
      const tracker = lazyTypeServicesTrackers.get(parserServices);
      if (tracker !== undefined && !tracker.materialized) {
        releaseFrameNodes(parsed);
      }
    }
  }
}

function lintFileBody(
  fileInput: CompactFileLintInput,
  context: LintContext,
  parsed: ReturnType<typeof decodeFrame>,
  parserServices: ParserServices | undefined,
  hasServicesFactory: boolean,
  result: LintFileResult,
): LintFileResult {
  const sourceText = parsed.text,
    hadBOM = parsed.hasBOM;
  const ast = parsed.ast,
    lso = parsed.lineStarts,
    parsedUtf16ToByte = parsed.utf16ToByte;
  const tokenComments = getFrameTokenCommentSource(parsed);

  // ── 3. scope-manager factory (lazy) ──────────────────────────────
  // ESLint v10: sourceType / ecmaVersion / globals are top-level fields
  // of `languageOptions`. No legacy positions are accepted.
  // Go pre-projects scope options (`req.scope`), so JS scope analysis never
  // reads `parserServices.program` (keeping lazy Program probes cold and
  // allowing deferred `getScope()` calls after the type-service client closes).
  // ESLint v10 guarantees `languageOptions.parserOptions` is an object when a
  // parser runs (e.g. `@typescript-eslint/no-deprecated` destructures it
  // directly). Default missing `parserOptions` to `{}` when parser services
  // are attached without writing derived parser flags back into it.
  const languageOptions =
    hasServicesFactory && !fileInput.languageOptions?.parserOptions
      ? { ...fileInput.languageOptions, parserOptions: {} }
      : fileInput.languageOptions;
  // Bind the same globals object for the whole file. Rules may replace
  // languageOptions.globals before the first lazy scope access.
  const globals = languageOptions?.globals;
  const parserOptions = languageOptions?.parserOptions;
  const ecmaFeatures = parserOptions?.ecmaFeatures;
  const scope = fileInput.scope;
  const typeServices = fileInput.typeServices;
  // Extract primitives before declaring any closure in `lintFileBody`: V8
  // allocates one shared FunctionContext per scope, so capturing `fileInput` or
  // `context` inside any closure here would cause closures retained on
  // `SourceCode`/`AST` (`scopeManagerFactory`, lazy token/comment getters) to
  // pin `frame`.
  const hasWorkerTypeServices =
    parserServices !== undefined && typeServices !== undefined;
  const workerHasTypedProgram =
    hasWorkerTypeServices && typeServices.syntaxOnly !== true;
  const hasTypedProgram = () =>
    hasWorkerTypeServices
      ? workerHasTypedProgram
      : parserServices?.program != null;
  const isTsxFile = fileInput.filePath.toLowerCase().endsWith('.tsx');
  const createScopeManager = makeScopeManagerFactory(ast, {
    filePath: fileInput.filePath,
    sourceType: languageOptions?.sourceType ?? 'module',
    ecmaVersion: languageOptions?.ecmaVersion,
    // Forward each ecmaFeatures-derived knob the scope analyzers
    // honour. Pre-fix, the runner hard-coded `impliedStrict: true`
    // and ignored `globalReturn` entirely, silently breaking
    // sourceType:'script' bundles and Node CJS scripts. Defaults
    // are filled in by `scope-factory` to match ESLint v10.
    impliedStrict: ecmaFeatures?.impliedStrict,
    globalReturn: ecmaFeatures?.globalReturn,
    ...(scope !== undefined
      ? {
          useTsScope: scope.typescript === true,
          jsxPragma: scope.jsxPragma ?? null,
          jsxFragmentName: scope.jsxFragment ?? null,
          lib: scope.lib,
        }
      : {
          useTsScope: workerHasTypedProgram || undefined,
          jsxFragmentName: workerHasTypedProgram
            ? null
            : isTsxFile
              ? 'Fragment'
              : undefined,
        }),
  });
  const scopeManagerFactory = () => {
    const sm = createScopeManager();
    // Seed lazily in a single pass matching ESLint v10 precedence:
    //   ECMAScript version defaults < CommonJS defaults < languageOptions.globals
    //   < file-level inline global declarations.
    const inlineScope = getEngineInlineScopeConfig(sharedSourceCode);
    applyDeclaredGlobals(sm, {
      ecmaVersion: languageOptions?.ecmaVersion,
      sourceType: languageOptions?.sourceType,
      globals,
      inlineGlobals: inlineScope.inlineGlobals,
      exportedVariables: inlineScope.exportedVariables,
    });
    return sm;
  };

  // ── 4. shared SourceCode + per-rule contexts ─────────────────────
  // Build ONE SourceCode for the file. Every rule context wires the
  // same instance via `opts.sourceCode`, so the lazy caches (tokens,
  // comments, scopeManager) prime once and are reused across rules.
  // `parsedComments` is the Go-projected compact comment list — when
  // present, `getAllComments` builds an ESLint-shape Comment[] directly
  // (cheap loc adapter) instead of invoking the full text tokenizer.
  const sharedSourceCode = createSourceCode(
    new LazySourceCodeBuildInput(
      sourceText,
      ast,
      scopeManagerFactory,
      lso,
      // Go already removed exactly one BOM; thread the original-file flag so
      // `SourceCode.hasBOM` reflects whether the source on disk started
      // with a BOM (matches ESLint's API).
      hadBOM,
      tokenComments,
    ),
  );
  if (parserServices) {
    sharedSourceCode.parserServices = parserServices;
  }

  // ESLint v10's espree attaches `Program.tokens` (and `Program.comments`)
  // to the AST root directly. the frame decoder doesn't, so plugin rules that
  // read `program.tokens` (e.g. `eslint-plugin-import/no-empty-named-blocks`)
  // see `undefined` and throw. Attach a lazy getter that delegates to
  // the shared SourceCode's tokenizer — only pays the tokenize cost if
  // a rule actually consumes the field.
  if (!('tokens' in ast)) {
    // Memoize on first access. `getTokens(ast)` rebuilds the array
    // every call (each call allocates a fresh `out` and re-walks the
    // tokens stream), so `program.tokens !== program.tokens` pre-fix.
    // Rules that use the tokens array as a WeakMap/Set key or rely on
    // `===` identity (e.g. caching token-derived metadata across
    // listener invocations) silently failed. ESLint v10 attaches the
    // array once on the AST root; we match by caching after the first
    // get and serving the same reference thereafter.
    let cached: ReturnType<typeof sharedSourceCode.getTokens> | undefined;
    Object.defineProperty(ast, 'tokens', {
      get() {
        if (cached === undefined) cached = sharedSourceCode.getTokens(ast);
        return cached;
      },
      configurable: true,
      enumerable: false,
    });
  }
  // Mirror `comments` onto the AST root for the same reason as
  // `tokens` above. `eslint-plugin-jsdoc`'s comment walker,
  // `eslint-plugin-comment-length`, and several `eslint-plugin-import`
  // top-level scanners read `program.comments` directly (rather than
  // going through `sourceCode.getAllComments()`). Without this getter
  // they get `undefined` and `.length` / `.forEach` throw a TypeError.
  if (!('comments' in ast)) {
    // Memoize for the same `===` identity reasons as `tokens` above.
    // `getAllComments()` returns `_comments.slice()` (new array every
    // call) under the hood, so identity-sensitive consumers would see
    // a different array every read pre-fix.
    let cached: ReturnType<typeof sharedSourceCode.getAllComments> | undefined;
    Object.defineProperty(ast, 'comments', {
      get() {
        if (cached === undefined) cached = sharedSourceCode.getAllComments();
        return cached;
      },
      configurable: true,
      enumerable: false,
    });
  }

  const ruleContexts: Array<{ name: string; ctx: RuleContext }> = [];
  const taggedListenerMaps: Array<{
    ruleName: string;
    listeners: Record<string, ListenerFn | ListenerFn[]>;
  }> = [];
  const ruleErrors: Array<{ rule: string; message: string }> = [];
  // Per-rule execution time (ms). Allocated only when the wire request
  // asked for timing; listeners are wrapped at registration below, so
  // the disabled path pays nothing per visited node.
  const ruleTimes: Record<string, number> | undefined = fileInput.collectTiming
    ? {}
    : undefined;

  // Keep rule state local to this loop. A closure capturing either output
  // array would let the AST's lazy accessors retain every rule and listener.
  const prepared = 'ruleSlots' in context;
  const slots = prepared
    ? context.ruleSlots
    : resolveRuleSlots(context.seed, context.loadedPlugins);
  for (const slot of slots) {
    const { ruleName } = slot;
    if (slot.kind === 'missing') {
      ruleErrors.push({
        rule: ruleName,
        message: 'rule not found in any loaded plugin',
      });
      continue;
    }
    const { rule: ruleAny, config } = slot;
    let ctx: RuleContext;
    let returnedListeners: Record<string, ListenerFn | ListenerFn[]>;
    let createStart = 0;
    let createStarted = false;
    try {
      ctx = createRuleContext({
        ruleName,
        filePath: fileInput.filePath,
        cwd: prepared ? context.cwd : context.seed.cwd,
        userOptions: config.options ?? [],
        sharedJsonOptions: prepared,
        plainUserOptions: slot.plainUserOptions,
        schema: () => ruleAny.meta?.schema as never,
        schemaCacheOwner: ruleAny,
        defaultOptions: ruleAny.meta?.defaultOptions,
        settings: fileInput.settings ?? {},
        // Forward `languageOptions` as-is. The wire shape mirrors
        // ESLint v10 exactly — `ecmaVersion` / `sourceType` / `globals`
        // at the top level, parser-specific `ecmaFeatures` nested under
        // `parserOptions` — so plugin rules reading
        // `ctx.languageOptions.ecmaVersion` or
        // `ctx.languageOptions.parserOptions.ecmaFeatures.jsx` see the
        // exact same paths they would in ESLint itself (FileContext in
        // ESLint just stores the reference unchanged).
        languageOptions,
        text: sourceText,
        lsoCache: lso,
        sourceCode: sharedSourceCode,
        messages: ruleAny.meta?.messages,
        collectFixes: fileInput.collectFixes,
        suggestionsMode: fileInput.suggestionsMode,
      });
      if (ruleTimes) {
        createStart = performance.now();
        createStarted = true;
      }
      returnedListeners = ruleAny.create?.(ctx) ?? {};
    } catch (err) {
      if (err instanceof FrameCancelled) throw err;
      const message = (err as Error)?.message ?? String(err);
      // Files outside any configured TypeScript project (gap files or
      // `project: false`) have no Program. Skip standard `@typescript-eslint`
      // missing-type-info throws instead of failing the file, matching native
      // `RequiresTypeInfo` rule filtering.
      if (isMissingTypeInfoError(err, message) && !hasTypedProgram()) {
        continue;
      }
      ruleErrors.push({
        rule: ruleName,
        message: `create: ${message}`,
      });
      continue;
    } finally {
      if (ruleTimes && createStarted) {
        ruleTimes[ruleName] =
          (ruleTimes[ruleName] ?? 0) + (performance.now() - createStart);
      }
    }
    if (ruleTimes) {
      returnedListeners = wrapListenersWithTiming(
        returnedListeners,
        ruleName,
        ruleTimes,
      );
    }

    // Standard ESLint plugin API: `rule.create(ctx)` returns the listener
    // map. We no longer expose `ctx.on` / `ctx.onExit` — those were a
    // rslint-only extension that wasn't part of ESLint's public surface
    // and risked overriding standard returned listeners via spread
    // merge. Plugins write straight ESLint and we use that as-is.
    //
    // Listener wrapping previously existed to feed `ctx.getAncestors()`
    // its "current node" register (the v8 no-arg form). ESLint v9
    // removed `context.getAncestors()` outright — plugins should use
    // `sourceCode.getAncestors(node)` instead — so the wrap is gone
    // and listeners flow straight to the merger.
    ruleContexts.push({ name: ruleName, ctx });
    taggedListenerMaps.push({ ruleName, listeners: returnedListeners });
  }

  // ── 5. merge + visit ──────────────────────────────────────────────
  const mergedListeners = mergeListeners(taggedListenerMaps);
  // #3: surface selector-compile failures (an invalid esquery selector in a
  // plugin rule) as per-rule errors. `mergeListeners` skipped the bad
  // selectors and recorded them rather than throwing out of `lintFile`.
  for (const se of mergedListeners.selectorErrors) {
    if (se.ruleName) {
      ruleErrors.push({
        rule: se.ruleName,
        message: `invalid selector '${se.selector}': ${se.message}`,
      });
    }
  }
  let fatalTypeServiceRules: Set<string> | undefined;
  const hasListeners =
    mergedListeners.esqueryList.enter.length > 0 ||
    mergedListeners.esqueryList.exit.length > 0;
  const visitResult = hasListeners
    ? visit(ast, mergedListeners, {
        cancelFlag: fileInput.cancelFlag,
        onListenerError: ({ ruleName, selector, node, err }) => {
          if (err instanceof FrameCancelled) throw err;
          const message = (err as Error)?.message ?? String(err);
          if (isMissingTypeInfoError(err, message) && !hasTypedProgram()) {
            return;
          }
          if (ruleName && isFatalTypeServiceError(err, message)) {
            if (fatalTypeServiceRules?.has(ruleName)) {
              return;
            }
            (fatalTypeServiceRules ??= new Set()).add(ruleName);
          }
          // Structured rule-level attribution: write one ruleErrors entry
          // per (rule, listener-throw). This is what surfaces in the
          // per-file result back to Go and ultimately to the user's
          // diagnostic stream — without it the user only sees stderr,
          // which the LSP path doesn't even render.
          //
          // Stderr is still emitted as a dedup'd one-liner so a flood
          // of identical (selector, errMsg) pairs doesn't drown the
          // terminal during interactive runs. But ruleErrors is the
          // authoritative channel: every throw lands there.
          if (ruleName) {
            ruleErrors.push({
              rule: ruleName,
              message: `listener for '${selector}' threw on ${node.type}: ${message}`,
            });
          }
          const key = `${ruleName ?? '?'}::${selector}::${message.slice(0, 100)}`;
          if (!_listenerErrorDedup.has(key)) {
            // Capped insertion. Without the cap, a long-lived worker in
            // an LSP session that lints many files with rotating errors
            // accumulates the Set monotonically; entries are useless old
            // (selector, errMsg) pairs that no longer reflect current
            // user code. The cap discards a single oldest entry when full
            // — FIFO via insertion order on Set (Set iterators yield
            // insertion order per the spec) — which is fine since
            // dedup is purely a stderr-spam guard, not a correctness
            // contract.
            if (_listenerErrorDedup.size >= LISTENER_ERROR_DEDUP_MAX) {
              // `.values().next().value` on a Set<string> is already typed
              // as `string | undefined`; no cast needed.
              const oldest = _listenerErrorDedup.values().next().value;
              if (oldest !== undefined) _listenerErrorDedup.delete(oldest);
            }
            _listenerErrorDedup.add(key);
            // Plugin `console.*` is intentionally NOT monkey-patched in
            // the worker (see `lint-worker.ts`). The host spawns the
            // worker with `{ stdout: true, stderr: true }` and forwards
            // both streams to `onLog`, so a plain `console.error` here
            // reaches the host's log channel under both CLI and LSP
            // without altering plugin-visible console behavior.
            console.error(
              `[ecma-language-plugin] ${ruleName ?? 'anonymous'} listener for ${selector} on ${node.type} threw: ${message}`,
            );
          }
        },
      })
    : visit(ast, mergedListeners, { cancelFlag: fileInput.cancelFlag });
  result.cancelled = visitResult.cancelled;
  if (result.cancelled) {
    // Discard partial diagnostics and fixes from a cancelled traversal.
    return result;
  }

  // ── 6. drain diagnostics ─────────────────────────────────────────
  //
  // Convert every offset from runner-internal UTF-16 code-unit indices
  // to UTF-8 byte offsets. Two units of measurement collide at the
  // wire boundary:
  //
  //   - the frame carries offsets in UTF-16 code units (matching JS
  //     string indexing). Token API, sourceCode.getText, fixer ranges
  //     — every piece of runner-internal code naturally operates in
  //     this unit.
  //   - Go's `scanner.GetECMALineAndUTF16CharacterOfPosition`, which
  //     turns the wire `startPos` into a final line/column for user
  //     display, takes UTF-8 byte offsets as input (empirically
  //     verified — see `TestScannerPosUnit_UTF8Bytes` in
  //     `internal/linter`).
  //
  // Without this conversion, files with any multi-byte UTF-8 char
  // (CJK text, emoji, arrow glyphs like `➜`) produce diagnostics
  // whose column is shifted back by (bytes_consumed - utf16_units)
  // for every char that appears before the diagnostic in the file.
  // The shift is invisible on pure-ASCII codebases — which is exactly
  // why the bug went unnoticed until a real i18n-heavy project was
  // linted.
  // Stage diagnostics in UTF-16 units first (the unit that comments,
  // tokens, and rule report sites all share). The disable-directive
  // filter compares diagnostic.startPos to comment range offsets — both
  // must be in the same unit. We delay the UTF-16→UTF-8 conversion (the
  // wire boundary) until AFTER filtering so we don't have to also
  // re-shift the directive offsets.
  const staged: Diagnostic[] = [];
  for (const { ctx } of ruleContexts) {
    const diags = ctx._drainDiagnostics();
    for (const d of diags) staged.push(d);
  }

  // ── 7. apply disable directives (UTF-16 units) ──────────────────
  //
  // Reads engine-private directives directly from the worker-owned
  // `sharedSourceCode` rather than a rule's `ctx.sourceCode`, so a plugin
  // that wraps or replaces `ctx.sourceCode` on its own context cannot bypass
  // file-wide disable directives.
  //
  // Skip entirely when no rule contexts or no staged diagnostics exist:
  // zero diagnostics → nothing to filter, avoiding comment materialization on
  // the clean-file hot path.
  const filteredDiagnostics =
    ruleContexts.length === 0 || staged.length === 0
      ? staged
      : applyDisableDirectives({
          directives: getEngineDisableDirectives(sharedSourceCode),
          diagnostics: staged,
          lineStartOffsets: lso,
        });

  // ── 8. UTF-16 → UTF-8 conversion + wire push ────────────────────
  // Building the per-character UTF-16→UTF-8 map is O(N) over the
  // source text. When the file produced no diagnostics (empirically
  // ~60% of files on a clean codebase), every byte of that map is
  // unused. Gate the build on having something to convert.
  if (filteredDiagnostics.length > 0) {
    const hasParsedUtf16ToByte = parsedUtf16ToByte !== undefined;
    const mapper =
      parsedUtf16ToByte !== undefined
        ? {
            toByte: (pos: number): number => parsedUtf16ToByte[pos],
            isSplitScalar: (off: number): boolean =>
              off > 0 && parsedUtf16ToByte[off] === parsedUtf16ToByte[off - 1],
          }
        : createUtf16ToByteMapper(sourceText);
    // Offsets index from 0 to `sourceText.length` inclusive (one-past-end
    // `endPos` maps to the total UTF-8 byte length). Clamp every offset
    // before lookup so a plugin that reports `{ loc: { line: 9999, column: 5 } }`
    // (or fixes that reference a stale node range) gets a deterministic
    // in-range byte offset instead of `undefined` leaking onto the wire.
    const clamp = (pos: number): number => {
      if (!Number.isFinite(pos) || pos < 0) return 0;
      if (pos > sourceText.length) return sourceText.length;
      return Math.trunc(pos);
    };
    const toByte = (pos: number): number => mapper.toByte(clamp(pos));
    const convertFix = (fix: DiagnosticFix): DiagnosticFix => {
      const sourceParts = takeFixParts(fix);
      // Preserve ESLint's `[-1, end]` BOM-removal sentinel (e.g. `[-1, 0]`
      // from `unicode-bom`) without clamping -1 to 0 or indexing `toByte(-1)`.
      const isBomRemoval =
        fix.range[0] === -1 &&
        Number.isFinite(fix.range[1]) &&
        fix.range[1] >= 0;
      let start = isBomRemoval ? 0 : clamp(fix.range[0]),
        end = clamp(fix.range[1]);
      // Byte ranges cannot split a scalar. Carry its retained UTF-16 half
      // in the replacement text and expand the range to the scalar edges.
      const prefix =
        !isBomRemoval && mapper.isSplitScalar(start) ? sourceText[--start] : '';
      const suffix = mapper.isSplitScalar(end) ? sourceText[end++] : '';
      let parts: FixTextPart[] | undefined;
      if (hasParsedUtf16ToByte && sourceParts) {
        // Source spans are copied by Go from the exact frozen bytes. Only
        // partial scalar edges become text; adjacent text stays one string
        // so independently emitted surrogate halves combine before encoding.
        const sourceFragments: FixTextPart[] = [];
        let pending = prefix;
        const flush = (): void => {
          if (pending)
            sourceFragments.push({
              text: pending.replace(UNPAIRED_SURROGATE, '\ufffd'),
            });
          pending = '';
        };
        for (const part of sourceParts) {
          if (typeof part === 'string') {
            pending += part;
            continue;
          }
          let from = clamp(part[0]),
            to = clamp(part[1]);
          if (from === to) continue;
          if (mapper.isSplitScalar(from)) pending += sourceText[from++];
          const trailing =
            to > from && mapper.isSplitScalar(to) ? sourceText[--to] : '';
          if (from < to) {
            flush();
            sourceFragments.push({
              sourceRange: [mapper.toByte(from), mapper.toByte(to)],
            });
          }
          pending += trailing;
        }
        pending += suffix;
        flush();
        parts = sourceFragments;
      }
      // Go consumes UTF-8 replacement text. Normalize after concatenation,
      // matching Node's string encoding without passing lone surrogates
      // through JSON transports with different Unicode admission rules.
      const text = (prefix + fix.text + suffix).replace(
        UNPAIRED_SURROGATE,
        '\ufffd',
      );
      const range: [number, number] = [
        isBomRemoval ? -1 : mapper.toByte(start),
        mapper.toByte(end),
      ];
      // Plugin fixes may be frozen, shared or carry arbitrary metadata.
      // Only framework-owned source fragments belong in the wire result.
      return parts ? { range, text, parts } : { range, text };
    };
    for (const d of filteredDiagnostics) {
      d.startPos = toByte(d.startPos);
      d.endPos = toByte(d.endPos);
      if (d.fixes && d.fixes.length > 0) {
        for (let i = 0; i < d.fixes.length; i++) {
          const fix = convertFix(d.fixes[i]);
          d.fixes[i] = fix;
          result.fixes.push(fix);
        }
      }
      if (d.suggestions && d.suggestions.length > 0) {
        for (const s of d.suggestions) {
          if (s.fixes) {
            for (let i = 0; i < s.fixes.length; i++) {
              s.fixes[i] = convertFix(s.fixes[i]);
            }
          }
        }
        result.suggestionsCount += d.suggestions.length;
      }
      result.diagnostics.push(d);
    }
  }

  if (ruleErrors.length > 0) result.ruleErrors = ruleErrors;
  if (ruleTimes) result.ruleTimes = ruleTimes;
  return result;
}

function isMissingTypeInfoError(err: unknown, message: string): boolean {
  if (
    err instanceof TypeError ||
    err instanceof ReferenceError ||
    err instanceof RangeError ||
    err instanceof SyntaxError ||
    err instanceof URIError ||
    err instanceof EvalError
  ) {
    return false;
  }
  if (err instanceof Error && err.name === 'TypeServiceClosedError') {
    return false;
  }
  return (
    message.includes(
      "You have used a rule which requires type information, but don't have parserOptions set",
    ) ||
    message.includes(
      'You have used a rule which requires parserServices to be generated.',
    ) ||
    message === 'semantic queries require a typed project'
  );
}

function isFatalTypeServiceError(err: unknown, message: string): boolean {
  if (err instanceof Error && err.name === 'TypeServiceClosedError') {
    return true;
  }
  return (
    message === 'type service client is closed' ||
    message.startsWith('type service session is closed') ||
    message === 'type service session is stale or closed' ||
    message === 'type service session is unusable after an internal panic' ||
    message === 'file type services are closed'
  );
}

/**
 * Wrap every listener of one rule so its execution time accrues to
 * `ruleTimes[ruleName]`. A throwing listener still gets its time recorded
 * (the visit loop catches and reports the error via `onListenerError`).
 */
function wrapListenersWithTiming(
  listeners: Record<string, ListenerFn | ListenerFn[]>,
  ruleName: string,
  ruleTimes: Record<string, number>,
): Record<string, ListenerFn | ListenerFn[]> {
  const wrapFn = (fn: ListenerFn): ListenerFn => {
    return (node) => {
      const start = performance.now();
      try {
        fn(node);
      } finally {
        ruleTimes[ruleName] =
          (ruleTimes[ruleName] ?? 0) + (performance.now() - start);
      }
    };
  };
  const wrapped: Record<string, ListenerFn | ListenerFn[]> = {};
  for (const [selector, value] of Object.entries(listeners)) {
    if (Array.isArray(value)) {
      wrapped[selector] = value.map((fn) =>
        typeof fn === 'function' ? wrapFn(fn) : fn,
      );
    } else {
      wrapped[selector] = typeof value === 'function' ? wrapFn(value) : value;
    }
  }
  return wrapped;
}

// Per-Worker dedup: prevents the same (selector, errorMessage) from
// flooding stderr if many nodes hit the same buggy listener.
// Capped dedup Set: at most LISTENER_ERROR_DEDUP_MAX (selector, errMsg)
// pairs are remembered to prevent stderr flooding. When full, the
// oldest entry is evicted (insertion-order via Set iteration).
//
// Cap = 1024 is well above the realistic worst case (each rule has
// maybe 5-10 distinct selectors × maybe 10 distinct error messages per
// rule = ~100 unique keys per rule). 1024 covers ~10 buggy rules
// simultaneously without forgetting recent failures, and bounds memory
// to a few hundred KB max even under pathological growth.
const LISTENER_ERROR_DEDUP_MAX = 1024;
const _listenerErrorDedup = new Set<string>();
