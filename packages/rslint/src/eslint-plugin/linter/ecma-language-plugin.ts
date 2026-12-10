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

import { types as utilTypes } from 'node:util';

import { getNativeBinding } from '../../native/binding.js';
import type { PluginFileTypeServices } from '../plugin/type-service-protocol.js';
import type { PluginFileScope } from '../plugin/plugin-lint-protocol.js';
import type { SharedBytes } from '../../native/types.js';
import {
  decodeFrame,
  FrameCancelled,
  checkFrameCancellation,
} from '../../languages/js/frame.js';
import { createUtf16ToByteMapper } from '../../languages/js/positions.js';
import {
  applyDeclaredGlobals,
  makeScopeManagerFactory,
  prepareConfigGlobals,
  type PreparedConfigGlobals,
} from '../../languages/js/scope-factory.js';
import { applyOptionDefaults } from './options-defaults.js';
import { mergeListeners, visit } from './listener-merge.js';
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
export interface CompactFileLintInput {
  readonly filePath: string;
  readonly typeServices?: PluginFileTypeServices;
  readonly scope?: PluginFileScope;
  readonly frame: Uint8Array | SharedBytes;
  readonly collectFixes: boolean;
  readonly suggestionsMode: SuggestionsMode;
  readonly collectTiming?: boolean;
}

/** Shared config-level fields interned per worker slot. */
export interface LintContextSeed {
  readonly cwd?: string;
  readonly rules: Record<string, RuleConfig>;
  readonly languageOptions?: LanguageOptions;
  readonly settings?: Record<string, unknown>;
}

type RuleDefinitionLike = {
  meta?: RuleConfig['meta'] & { defaultOptions?: readonly unknown[] };
  create?: (ctx: RuleContext) => Record<string, ListenerFn | ListenerFn[]>;
};

type OptionTemplateState =
  | { readonly kind: 'uninitialized' }
  | { readonly kind: 'empty' }
  | { readonly kind: 'primitives'; readonly values: readonly unknown[] }
  | { readonly kind: 'tree'; readonly values: readonly unknown[] }
  | { readonly kind: 'fallback' };

type PreparedRuleSlot =
  | {
      readonly kind: 'missing';
      readonly ruleName: string;
    }
  | {
      readonly kind: 'resolved';
      readonly ruleName: string;
      readonly rule: RuleDefinitionLike;
      readonly userOptions: readonly unknown[];
      template: OptionTemplateState;
    };

type SettingsTemplateState =
  | { readonly kind: 'empty' }
  | { readonly kind: 'tree'; readonly value: Record<string, unknown> }
  | { readonly kind: 'fallback'; readonly value: Record<string, unknown> };

/**
 * Pre-resolved context state reusable across every file task sharing an
 * interned worker context. Eliminates per-file `Object.entries(rules)`,
 * repeated JSON-schema default traversal, `process.cwd()` lookups, and
 * `languageOptions.globals` re-normalization, while materializing writable,
 * file-local `options`, `settings`, and `languageOptions` wrappers so rules
 * can mutate `context.options` in place (matching ESLint v10) without leaking
 * across files or freezing plugin `meta.defaultOptions` exports.
 */
export interface PreparedLintContext {
  readonly cwd: string;
  readonly rawLanguageOptions: LanguageOptions | undefined;
  readonly settingsTemplate: SettingsTemplateState;
  readonly preparedGlobals: PreparedConfigGlobals;
  readonly ruleSlots: readonly PreparedRuleSlot[];
}

function isPrimitiveOptionValue(value: unknown): boolean {
  if (value === null || value === undefined) return true;
  const t = typeof value;
  return t === 'string' || t === 'number' || t === 'boolean' || t === 'bigint';
}

function isPlainCloneableTree(value: unknown, seen: Set<object>): boolean {
  if (isPrimitiveOptionValue(value)) return true;
  if (typeof value !== 'object' || value === null) return false;
  const obj: object = value;
  if (utilTypes.isProxy(obj)) return false;
  if (seen.has(obj)) return false;
  seen.add(obj);

  if (obj instanceof RegExp) {
    return (
      Object.getPrototypeOf(obj) === RegExp.prototype &&
      obj.lastIndex === 0 &&
      Object.getOwnPropertySymbols(obj).length === 0 &&
      Object.getOwnPropertyNames(obj).length === 1
    );
  }

  if (Array.isArray(obj)) {
    if (
      Object.getPrototypeOf(obj) !== Array.prototype ||
      Object.getOwnPropertySymbols(obj).length !== 0 ||
      Object.getOwnPropertyNames(obj).length !== obj.length + 1
    ) {
      return false;
    }
    for (let i = 0; i < obj.length; i++) {
      const desc = Object.getOwnPropertyDescriptor(obj, i);
      if (
        !desc ||
        desc.get !== undefined ||
        desc.set !== undefined ||
        !desc.enumerable ||
        !isPlainCloneableTree(desc.value, seen)
      ) {
        return false;
      }
    }
    return true;
  }

  const proto = Object.getPrototypeOf(obj);
  if (
    (proto !== Object.prototype && proto !== null) ||
    Object.getOwnPropertySymbols(obj).length !== 0
  ) {
    return false;
  }
  const names = Object.getOwnPropertyNames(obj);
  for (let i = 0; i < names.length; i++) {
    const desc = Object.getOwnPropertyDescriptor(obj, names[i]);
    if (
      !desc ||
      desc.get !== undefined ||
      desc.set !== undefined ||
      !desc.enumerable ||
      !isPlainCloneableTree(desc.value, seen)
    ) {
      return false;
    }
  }
  return true;
}

function clonePlainTree<T>(value: T): T {
  if (value === null || typeof value !== 'object') return value;
  if (value instanceof RegExp) {
    return new RegExp(value.source, value.flags) as unknown as T;
  }
  if (Array.isArray(value)) {
    const out = new Array<unknown>(value.length);
    for (let i = 0; i < value.length; i++) {
      out[i] = clonePlainTree(value[i]);
    }
    return out as unknown as T;
  }
  const proto = Object.getPrototypeOf(value);
  const out = (proto === null ? Object.create(null) : {}) as Record<
    string,
    unknown
  >;
  const keys = Object.keys(value);
  for (let i = 0; i < keys.length; i++) {
    const k = keys[i];
    const cloned = clonePlainTree((value as Record<string, unknown>)[k]);
    if (k === '__proto__') {
      Object.defineProperty(out, k, {
        value: cloned,
        writable: true,
        enumerable: true,
        configurable: true,
      });
    } else {
      out[k] = cloned;
    }
  }
  return out as unknown as T;
}

function buildSettingsTemplate(
  rawSettings: Record<string, unknown> | undefined,
): SettingsTemplateState {
  if (rawSettings === undefined) {
    return { kind: 'empty' };
  }
  if (isPlainCloneableTree(rawSettings, new Set<object>())) {
    if (
      Object.getPrototypeOf(rawSettings) === Object.prototype &&
      Object.keys(rawSettings).length === 0
    ) {
      return { kind: 'empty' };
    }
    return { kind: 'tree', value: clonePlainTree(rawSettings) };
  }
  return { kind: 'fallback', value: rawSettings };
}

function materializeFileSettings(
  template: SettingsTemplateState,
): Record<string, unknown> {
  if (template.kind === 'empty') return {};
  if (template.kind === 'tree') return clonePlainTree(template.value);
  try {
    return structuredClone(template.value);
  } catch {
    return { ...template.value };
  }
}

function materializeFileLanguageOptions(
  raw: LanguageOptions | undefined,
  hasServices: boolean,
): LanguageOptions | undefined {
  if (raw === undefined) {
    return hasServices ? { parserOptions: {} } : undefined;
  }
  const rawParserOptions = raw.parserOptions;
  if (rawParserOptions !== undefined) {
    return {
      ...raw,
      parserOptions: isPlainCloneableTree(rawParserOptions, new Set<object>())
        ? clonePlainTree(rawParserOptions)
        : { ...rawParserOptions },
    };
  }
  return hasServices ? { ...raw, parserOptions: {} } : { ...raw };
}

function materializePreparedRuleOptions(
  slot: Extract<PreparedRuleSlot, { kind: 'resolved' }>,
): unknown[] {
  const state = slot.template;
  if (state.kind === 'empty') {
    return [];
  }
  if (state.kind === 'primitives') {
    return state.values.slice();
  }
  if (state.kind === 'tree') {
    return clonePlainTree(state.values) as unknown[];
  }
  if (state.kind === 'fallback') {
    return applyOptionDefaults(
      slot.userOptions,
      slot.rule.meta?.schema as never,
      slot.rule.meta?.defaultOptions,
    );
  }

  // Lazy first activation: run inside `lintFileBody` so any throwing getter on
  // `rule.meta` / `rule.meta.schema` / `rule.meta.defaultOptions` is handled at
  // the per-task boundary instead of crashing the worker during registration.
  const computed = applyOptionDefaults(
    slot.userOptions,
    slot.rule.meta?.schema as never,
    slot.rule.meta?.defaultOptions,
  );
  if (computed.length === 0) {
    slot.template = { kind: 'empty' };
    return computed;
  }
  let allPrimitives = true;
  for (let i = 0; i < computed.length; i++) {
    if (!isPrimitiveOptionValue(computed[i])) {
      allPrimitives = false;
      break;
    }
  }
  if (allPrimitives) {
    slot.template = { kind: 'primitives', values: computed.slice() };
    return computed;
  }
  if (isPlainCloneableTree(computed, new Set<object>())) {
    slot.template = { kind: 'tree', values: clonePlainTree(computed) };
    return computed;
  }
  slot.template = { kind: 'fallback' };
  return computed;
}

export function prepareLintContext(
  seed: LintContextSeed,
  loadedPlugins: LoadedPlugins,
): PreparedLintContext {
  const cwd = seed.cwd || process.cwd();
  const rawLanguageOptions = seed.languageOptions;
  const settingsTemplate = buildSettingsTemplate(seed.settings);
  const preparedGlobals = prepareConfigGlobals(
    rawLanguageOptions?.ecmaVersion,
    rawLanguageOptions?.sourceType,
    rawLanguageOptions?.globals,
  );

  const ruleSlots: PreparedRuleSlot[] = [];
  for (const [ruleName, cfg] of Object.entries(seed.rules)) {
    const ruleDef = resolveRule(ruleName, loadedPlugins);
    if (ruleDef == null) {
      ruleSlots.push({ kind: 'missing', ruleName });
      continue;
    }
    ruleSlots.push({
      kind: 'resolved',
      ruleName,
      rule: ruleDef,
      userOptions: cfg.options ?? [],
      template: { kind: 'uninitialized' },
    });
  }
  return {
    cwd,
    rawLanguageOptions,
    settingsTemplate,
    preparedGlobals,
    ruleSlots,
  };
}

// End the private native-copy stack frame before rule execution starts. A
// block-local Buffer in lintFile can remain a stack root throughout the visit.
// Caller-owned inline frames retain their existing ownership.
function readFrame(
  frame: Uint8Array | SharedBytes,
  cancelFlag?: Int32Array,
): ReturnType<typeof decodeFrame> {
  checkFrameCancellation(cancelFlag);
  return decodeFrame(
    frame instanceof Uint8Array ? frame : getNativeBinding().readBytes(frame),
    cancelFlag,
  );
}

type ParserServices = object & { readonly program?: unknown };

type ParserOptions = NonNullable<
  LintFileRequest['languageOptions']
>['parserOptions'];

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
  const result: LintFileResult = {
    filePath: req.filePath,
    diagnostics: [],
    fixes: [],
    suggestionsCount: 0,
    cancelled: false,
  };

  try {
    return lintFileBody(
      req,
      req.cancelFlag,
      loadedPlugins,
      undefined,
      req,
      services,
      result,
    );
  } catch (err) {
    if (err instanceof FrameCancelled) {
      return {
        filePath: req.filePath,
        diagnostics: [],
        fixes: [],
        suggestionsCount: 0,
        cancelled: true,
      };
    }
    throw err;
  }
}

/**
 * Worker-internal fast path executing `lintFile` against a pre-computed
 * {@link PreparedLintContext}. Kept separate from `lintFile` so
 * `@rslint/core/eslint-plugin`'s public signature and `.d.ts` remain unchanged.
 */
export function lintFileWithContext(
  fileReq: CompactFileLintInput,
  cancelFlag: Int32Array | undefined,
  loadedPlugins: LoadedPlugins,
  preparedCtx: PreparedLintContext,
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

  try {
    return lintFileBody(
      fileReq,
      cancelFlag,
      loadedPlugins,
      preparedCtx,
      undefined,
      services,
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
  }
}

function lintFileBody(
  fileInput: CompactFileLintInput,
  cancelFlag: Int32Array | undefined,
  loadedPlugins: LoadedPlugins,
  preparedCtx: PreparedLintContext | undefined,
  rawReq: LintFileRequest | undefined,
  services:
    | ((
        frame: ReturnType<typeof decodeFrame>,
        parserOptions?: ParserOptions,
      ) => ParserServices)
    | undefined,
  result: LintFileResult,
): LintFileResult {
  const rawLanguageOptions = preparedCtx
    ? preparedCtx.rawLanguageOptions
    : rawReq?.languageOptions;
  let parsed: ReturnType<typeof decodeFrame> | undefined;
  let parserServices: ParserServices | undefined;
  try {
    parsed = readFrame(fileInput.frame, cancelFlag);
    parserServices = services?.(parsed, rawLanguageOptions?.parserOptions);
  } catch (err) {
    if (err instanceof FrameCancelled) result.cancelled = true;
    else
      result.parseError = `${parsed ? 'parser services' : 'frame'}: ${(err as Error)?.message ?? String(err)}`;
    return result;
  }
  const sourceText = parsed.text,
    hadBOM = parsed.hasBOM;
  const ast = parsed.ast,
    lso = parsed.lineStarts;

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
  const languageOptions = preparedCtx
    ? materializeFileLanguageOptions(
        preparedCtx.rawLanguageOptions,
        services !== undefined,
      )
    : services && !rawLanguageOptions?.parserOptions
      ? { ...rawLanguageOptions, parserOptions: {} }
      : rawLanguageOptions;
  const globals = languageOptions?.globals;
  const preparedGlobals = preparedCtx?.preparedGlobals;
  const parserOptions = languageOptions?.parserOptions;
  const ecmaFeatures = parserOptions?.ecmaFeatures;
  const filePath = fileInput.filePath;
  const scope = fileInput.scope;
  const typeServices = fileInput.typeServices;
  const collectFixes = fileInput.collectFixes;
  const suggestionsMode = fileInput.suggestionsMode;
  const collectTiming = fileInput.collectTiming;
  // Extract primitives before declaring any closure in `lintFileBody`: V8
  // allocates one shared FunctionContext per scope, so capturing `fileInput` or
  // `rawReq` inside any closure here would cause closures retained on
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
  const isTsxFile = filePath.toLowerCase().endsWith('.tsx');
  const createScopeManager = makeScopeManagerFactory(ast, {
    filePath,
    sourceType: languageOptions?.sourceType ?? 'module',
    ecmaVersion: languageOptions?.ecmaVersion,
    globals,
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
    // Computing the effective global table before resolving `through`
    // references preserves source order for disabled (`'off'`) names and lets
    // inline declarations override CommonJS/config defaults.
    const inlineScope = getEngineInlineScopeConfig(sharedSourceCode);
    applyDeclaredGlobals(sm, {
      ecmaVersion: languageOptions?.ecmaVersion,
      sourceType: languageOptions?.sourceType,
      globals,
      preparedGlobals,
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
  const sharedSourceCode = createSourceCode({
    text: sourceText,
    ast,
    scopeManagerFactory,
    // Go already removed exactly one BOM; thread the original-file flag so
    // `SourceCode.hasBOM` reflects whether the source on disk started
    // with a BOM (matches ESLint's API).
    hasBOM: hadBOM,
    parsedComments: parsed.comments,
    // Go-projected token stream (columnar, UTF-16). The SourceCode lazily rebuilds
    // Token[] from these on first token-API use.
    parsedTokens: {
      types: parsed.tokenTypes,
      starts: parsed.tokenStarts,
      ends: parsed.tokenEnds,
    },
  });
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
  const ruleTimes: Record<string, number> | undefined = collectTiming
    ? {}
    : undefined;

  const activateRule = (
    ruleName: string,
    ruleAny: RuleDefinitionLike,
    userOptions: readonly unknown[],
    resolvedOptions: readonly unknown[] | undefined,
    cwd: string | undefined,
    settings: Record<string, unknown>,
  ): void => {
    const ctx = createRuleContext({
      ruleName,
      filePath,
      cwd,
      userOptions,
      resolvedOptions,
      schema:
        resolvedOptions === undefined
          ? (ruleAny.meta?.schema as never)
          : undefined,
      defaultOptions:
        resolvedOptions === undefined
          ? ruleAny.meta?.defaultOptions
          : undefined,
      settings,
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
      collectFixes,
      suggestionsMode,
    });

    let returnedListeners: Record<string, ListenerFn | ListenerFn[]>;
    const createStart = ruleTimes ? performance.now() : 0;
    try {
      returnedListeners = ruleAny.create?.(ctx) ?? {};
    } catch (err) {
      if (err instanceof FrameCancelled) throw err;
      const message = (err as Error)?.message ?? String(err);
      // Files outside any configured TypeScript project (gap files or
      // `project: false`) have no Program. Skip standard `@typescript-eslint`
      // missing-type-info throws instead of failing the file, matching native
      // `RequiresTypeInfo` rule filtering.
      if (isMissingTypeInfoError(err, message) && !hasTypedProgram()) {
        return;
      }
      ruleErrors.push({
        rule: ruleName,
        message: `create: ${message}`,
      });
      return;
    } finally {
      if (ruleTimes) {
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
  };

  if (preparedCtx !== undefined) {
    const fileSettings = materializeFileSettings(preparedCtx.settingsTemplate);
    const slots = preparedCtx.ruleSlots;
    for (let i = 0; i < slots.length; i++) {
      const slot = slots[i];
      if (slot.kind === 'missing') {
        ruleErrors.push({
          rule: slot.ruleName,
          message: `rule not found in any loaded plugin`,
        });
        continue;
      }
      const resolvedOptions = materializePreparedRuleOptions(slot);
      activateRule(
        slot.ruleName,
        slot.rule,
        slot.userOptions,
        resolvedOptions,
        preparedCtx.cwd,
        fileSettings,
      );
    }
  } else if (rawReq !== undefined) {
    const fallbackSettings = rawReq.settings ?? {};
    const fallbackCwd = rawReq.cwd;
    for (const [ruleName, cfg] of Object.entries(rawReq.rules)) {
      const ruleDef = resolveRule(ruleName, loadedPlugins);
      if (ruleDef == null) {
        ruleErrors.push({
          rule: ruleName,
          message: `rule not found in any loaded plugin`,
        });
        continue;
      }
      activateRule(
        ruleName,
        ruleDef,
        cfg.options ?? [],
        undefined,
        fallbackCwd,
        fallbackSettings,
      );
    }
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
  const fatalTypeServiceRules = new Set<string>();
  const visitResult = visit(ast, mergedListeners, {
    cancelFlag,
    onListenerError: ({ ruleName, selector, node, err }) => {
      if (err instanceof FrameCancelled) throw err;
      const message = (err as Error)?.message ?? String(err);
      if (isMissingTypeInfoError(err, message) && !hasTypedProgram()) {
        return;
      }
      if (ruleName && isFatalTypeServiceError(err, message)) {
        if (fatalTypeServiceRules.has(ruleName)) {
          return;
        }
        fatalTypeServiceRules.add(ruleName);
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
  });
  result.cancelled = visitResult.cancelled;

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
    const parsedUtf16ToByte = parsed.utf16ToByte;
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
      let start = clamp(fix.range[0]),
        end = clamp(fix.range[1]);
      // Byte ranges cannot split a scalar. Carry its retained UTF-16 half
      // in the replacement text and expand the range to the scalar edges.
      const prefix = mapper.isSplitScalar(start) ? sourceText[--start] : '';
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
        mapper.toByte(start),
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
