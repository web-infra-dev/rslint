/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/**
 * ESLint-compatible RuleContext factory for plugins running inside the
 * runner Worker. Surface tracks **ESLint v10** — members removed in v10
 * (`getJSDocComment`,
 * `getTokenOrCommentBefore/After`, `isSpaceBetweenTokens`, plus the
 * legacy `context.parserPath`/`parserOptions`/`getSourceCode`/
 * `getFilename`/`getCwd`) are intentionally absent so misbehaving
 * plugins fail loudly instead of running against a degraded shim.
 *
 * This file owns the **RuleContext** layer:
 *
 *   - `createRuleContext(opts)` — per-rule, per-file context with
 *     `report()`, `options`, `settings`, `languageOptions`,
 *     `filename`, `physicalFilename`, `cwd`, `sourceCode`, and a
 *     private diagnostic collector drained via `_drainDiagnostics()`
 *     after the AST visit.
 *
 * The other plugin SDK modules own their respective APIs:
 *
 *   - `../source-code/source-code.ts` — `createSourceCode` + SourceCode
 *                                APIs (token/comment/scope/spacing).
 *   - `diagnostic-builder.ts` — `buildDiagnostic` + `normalizeReportArgs`
 *                                + diagnostic-related types.
 *
 * AST and JavaScript language data live in `languages/js`; SourceCode
 * and diagnostics are imported directly from their owning modules.
 */

import { SHARED_FIXER } from './fixer.js';
import {
  applyOptionDefaults,
  type RuleSchemaSource,
} from './options-defaults.js';
import type { SourceCode } from '../source-code/source-code.js';
import type { ESTreeNode, GlobalsConfig } from '../../languages/js/types.js';
import {
  buildDiagnostic,
  normalizeReportArgs,
  type Diagnostic,
  type MessagesMap,
  type ReportDescriptor,
  type SuggestionsMode,
} from './diagnostic-builder.js';

// ─────────────────────────────────────────────────────────────────────
// Public types
// ─────────────────────────────────────────────────────────────────────

/**
 * The forwarded subset of ESLint flat-config `languageOptions` exposed
 * to plugin rules as `context.languageOptions`.
 *
 * The core fields (`ecmaVersion`, `sourceType`, `globals`,
 * `parserOptions.ecmaFeatures`) match Go's `EslintPluginLintFile.LanguageOptions`
 * wire contract — any change to those fields must stay in sync with
 * `ecma-language-plugin.ts:LintFileRequest` and Go's wire type. The optional
 * TypeScript syntax-only flags (`emitDecoratorMetadata`,
 * `experimentalDecorators`, `isolatedDeclarations`) are forwarded to
 * `lintFile`'s `services` factory by direct callers and bridge wiring.
 */
export interface LanguageOptions {
  /**
   * ECMAScript version target — top-level in ESLint v10. Plugin rules
   * read this as `ctx.languageOptions.ecmaVersion`. The v8-era
   * `parserOptions.ecmaVersion` nesting is intentionally NOT mirrored
   * here: rslint targets v10 cleanly, and we don't expose this field
   * to user config, so there is no legacy v8 surface to preserve.
   */
  ecmaVersion?: number | 'latest';
  /** Module / script / commonjs — top-level in ESLint v10. Same rationale as `ecmaVersion`. */
  sourceType?: 'module' | 'script' | 'commonjs';
  globals?: GlobalsConfig;
  /**
   * Parser-specific extras: `ecmaFeatures` (`jsx` / `globalReturn` /
   * `impliedStrict`) plus optional TypeScript project/decorator flags. Custom
   * `parser` instances aren't supported by the runner, so we don't include
   * that field.
   */
  parserOptions?: {
    ecmaFeatures?: {
      jsx?: boolean;
      globalReturn?: boolean;
      impliedStrict?: boolean;
    };
    emitDecoratorMetadata?: boolean;
    experimentalDecorators?: boolean;
    isolatedDeclarations?: boolean;
    project?: unknown;
    projectService?: unknown;
  };
}

/**
 * Inputs to `createRuleContext`. Everything the rule needs to behave
 * identically to ESLint, plus the few knobs the runner uses to control
 * cost (suggestionsMode, collectFixes).
 */
export interface CreateContextOptions {
  ruleName: string; // e.g. 'unicorn/no-null'
  filePath: string;
  /** Working directory exposed as `context.cwd`; defaults to `process.cwd()`. */
  cwd?: string;
  /** Raw user options (before schema defaults). */
  userOptions: readonly unknown[];
  /** A native Worker plan reuses the same JSON user options across files. */
  sharedJsonOptions?: boolean;
  /** True when `userOptions` was already verified pure plain JSON at prepare time. */
  plainUserOptions?: boolean;
  /** rule.meta.schema (or lazy getter) for default-filling user options. */
  schema?: RuleSchemaSource;
  /** Owning rule object used to scope cached compiled schema defaults (ESLint parity). */
  schemaCacheOwner?: object;
  /**
   * `rule.meta.defaultOptions` (ESLint v10): per-slot default objects
   * that get deep-merged with the user's values before invocation. Many
   * unicorn rules use this to ship per-property booleans (e.g.
   * `prefer-number-properties`'s `{ checkInfinity: false, checkNaN: true }`)
   * that are NOT expressible as `schema[i].default`. Without forwarding
   * this, rules silently see `{}` for their options and diverge from
   * ESLint's diagnostic set.
   */
  defaultOptions?: readonly unknown[];
  /** Merged flat-config settings. */
  settings: Record<string, unknown>;
  /**
   * Forwarded `languageOptions` for this file. Read by plugin rules
   * via `context.languageOptions`. Many real-world plugins branch on
   * `languageOptions.parserOptions.ecmaFeatures.jsx`,
   * `languageOptions.sourceType`, or `languageOptions.globals` — passing
   * undefined here is acceptable but loses that compatibility surface.
   */
  languageOptions?: LanguageOptions;
  /** Source text (the wire-supplied byte source — not re-read from disk). */
  text: string;
  /**
   * Per-file line-start-offsets cache (already built by the frame decoder).
   * Forwarded into `buildDiagnostic` so the `descriptor.loc`
   * report path doesn't rebuild lso per report — `no-unused-vars` paths
   * `loc:` into every descriptor, making this a 70+ms wall hit on
   * vscode/src without the cache.
   */
  lsoCache?: number[];
  /**
   * The SourceCode for this file, built once by `lintFile` (carrying the Go-projected
   * token/comment streams) and shared across every rule + `applyDisableDirectives` so they
   * all hit the same lazy caches (tokens/comments/scopeManager). Required — per ESLint v10 a
   * RuleContext always has a SourceCode; there is no token-less mode.
   */
  sourceCode: SourceCode;
  /** rule.meta.messages map for messageId → template lookup. */
  messages?: MessagesMap;
  /**
   * Whether to materialise `descriptor.fix(fixer)` into the diagnostic's
   * `fixes` payload. The runner never applies fixes — application is the
   * caller's job (CLI fix-loop, LSP code-action). CLI sets this when
   * `--fix` is on; LSP sets it unconditionally so Quick Fix /
   * source.fixAll see plugin-rule fixes the same way they see native-rule
   * ones.
   */
  collectFixes: boolean;
  /** Suggestion handling: 'off' skips fix(fixer); 'eager' invokes it. */
  suggestionsMode: SuggestionsMode;
}

/**
 * The shape of the context object passed to `rule.create(ctx)`. ESLint's
 * actual type has many more fields; we expose what real plugins read.
 *
 * Surface tracks **ESLint v10** exactly — empirically pinned against
 * `eslint@10.x` so any v10 plugin reads the same property set whether
 * it runs under ESLint or rslint.
 */
export interface RuleContext {
  id: string;
  options: readonly unknown[];
  settings: Record<string, unknown>;
  /**
   * The full forwarded `languageOptions` object. Always present (never
   * undefined) — when the user's config didn't set anything, nested
   * fields stay undefined but the wrapper itself is here so a rule's
   * `ctx.languageOptions.globals` access doesn't crash.
   */
  languageOptions: LanguageOptions;
  filename: string;
  /**
   * Physical disk path of the file. For non-processor files this equals
   * `filename`. Distinct from `filename` only when ESLint applies a
   * processor that yields virtual sub-files; the runner doesn't run
   * processors today, so they're equal.
   */
  physicalFilename: string;
  cwd: string;
  sourceCode: SourceCode;

  // The reporter rules call.
  report(descriptor: ReportDescriptor): void;

  // Runner-only accessors (not part of ESLint's public surface).
  /** @internal */ _drainDiagnostics(): Diagnostic[];

  // NOTE: v10 removed the following from RuleContext entirely:
  //   parserPath, parserOptions,
  //   getSourceCode(), getFilename(), getCwd(), getPhysicalFilename(),
  //   getScope(), getAncestors(), getDeclaredVariables(),
  //   markVariableAsUsed().
  // Plugin code targeting v10 reads `sourceCode` / `filename` / `cwd`
  // directly or uses the `sourceCode.*` equivalents for scope helpers.
}

export type ListenerFn = (node: ESTreeNode) => void;

// ─────────────────────────────────────────────────────────────────────
// RuleContext factory
// ─────────────────────────────────────────────────────────────────────

/**
 * Build a RuleContext for one rule on one file. The context captures a
 * private diagnostic collector; the runner drains it via
 * `_drainDiagnostics()` after `rule.create(ctx)` returns and the AST
 * visit completes. Listener registration goes through the standard
 * ESLint `rule.create(ctx)` return value — the earlier rslint-only
 * `ctx.on()` / `ctx.onExit()` extension has been removed in favor of
 * straight ESLint API parity.
 */
export function createRuleContext(opts: CreateContextOptions): RuleContext {
  const { ruleName, filePath, settings, text, collectFixes, suggestionsMode } =
    opts;
  const messages = opts.messages ?? {};
  const finalOptions = applyOptionDefaults(
    opts.userOptions,
    opts.schema,
    opts.defaultOptions,
    opts.sharedJsonOptions,
    opts.plainUserOptions,
    opts.schemaCacheOwner,
  );

  // lintFile builds one SourceCode per file (carrying the Go-projected token/comment
  // streams) and passes the same instance to every rule's createRuleContext, so the lazy
  // state (tokens/comments/scopeManager) primes once and is reused across rules. Per ESLint
  // v10 it is always supplied — there is no token-less RuleContext.
  const sourceCode = opts.sourceCode;

  let diagnostics: Diagnostic[] | null = null;

  // Captured at construction so all callsites are stable references.
  const cwd = opts.cwd || process.cwd();

  // Build the languageOptions view passed to plugin rules. The wrapper
  // is always present (never undefined) so a rule's
  // `ctx.languageOptions.globals` access doesn't crash; nested fields
  // stay undefined when the user didn't set them.
  //
  // We do NOT deep-clone the user's input — plugins are expected to
  // treat languageOptions as read-only per ESLint convention. A
  // misbehaving plugin that mutates the object would leak across
  // files within a worker; if that turns out to happen we can
  // shallow-freeze, but the cost is real on hot lint paths so we
  // defer until needed.
  const languageOptions: LanguageOptions = opts.languageOptions ?? {};

  const ctx: RuleContext = {
    id: ruleName,
    options: finalOptions,
    settings,
    languageOptions,
    filename: filePath,
    // The runner doesn't run processors today, so the virtual filename
    // and the physical disk path are identical. If processor support
    // lands, the producer side must pass the underlying physical path
    // separately and this assignment splits.
    physicalFilename: filePath,
    cwd,
    sourceCode,

    report(...args: unknown[]) {
      // Accept BOTH the modern descriptor form (`report({...})`) and
      // ESLint's legacy positional forms. Mirrors the behavior of
      // `normalizeMultiArgReportCall` in ESLint's
      // `lib/linter/file-report.js`:
      //
      //   1 arg              → object descriptor (shallow-cloned so a
      //                        rule mutating the descriptor mid-report
      //                        can't desync downstream code).
      //   2+ args, args[1] = string → (node, message, data?, fix?)
      //   2+ args, otherwise        → (node, loc, message, data?, fix?)
      //
      // Without this branch, plugins authored against older ESLint
      // versions silently drop diagnostics — `descriptor.node` /
      // `descriptor.message` are both undefined, and `buildDiagnostic`
      // returns null in that case.
      const descriptor = normalizeReportArgs(args);
      const diag = buildDiagnostic({
        ruleName,
        descriptor,
        text,
        messages,
        fixer: SHARED_FIXER,
        collectFixes,
        suggestionsMode,
        lsoCache: opts.lsoCache,
      });
      if (diag) {
        if (diagnostics === null) diagnostics = [diag];
        else diagnostics.push(diag);
      }
    },

    // Returns owned diagnostics and clears the collector. Clean files allocate
    // no diagnostic array during rule execution; multiple drains return empty
    // arrays without sharing mutable state with subsequent reports.
    _drainDiagnostics: () => {
      if (diagnostics === null) return [];
      const out = diagnostics;
      diagnostics = null;
      return out;
    },
  };

  return ctx;
}
