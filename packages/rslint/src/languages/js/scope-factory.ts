/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/**
 * Scope-manager factory: pick the right scope analyzer for each file.
 *
 * Two implementations are bundled as runtime deps:
 *
 *   - `eslint-scope`                            for plain JS files
 *   - `@typescript-eslint/scope-manager`        for TypeScript files
 *
 * Both expose a compatible-enough surface for ESLint plugins: a top-level
 * `ScopeManager` with `acquire(node)`, `globalScope`, etc. The TS version
 * understands TS-specific binding rules (enum members, namespace exports,
 * type-only imports), which the plain JS analyzer does not — using
 * eslint-scope on `.ts` files would silently miscount `Variable.references`
 * for the TS-only constructs.
 *
 * Go pre-projects the TS/JS scope dialect, JSX runtime, and TS lib list into
 * `PluginFileScope`; standalone JS test callers without `scope` fall back to
 * file extension.
 * languageOptions can override globals (forwarded per-file in the wire request's
 * `languageOptions`, which Go computes via `GetConfigForFile`).
 */

import { types as utilTypes } from 'node:util';
import type { ScopeManager as EslintScopeManager } from 'eslint-scope';
// CJS-only scope analyzers, imported statically so rslib bundles them into the
// worker (consumers of @rslint/core don't need them at runtime). They run in
// the synchronous scope-analysis path, so a dynamic `import()` (async) isn't
// usable here. BOTH must use the namespace form (`import * as`): under rslib's
// CJS interop a DEFAULT import of these bundles to `undefined`, which crashed
// scope analysis on every .ts/.tsx file ("Cannot read properties of undefined
// (reading 'analyze')") while .js (eslint-scope) silently kept working.
import * as tsScopeManagerPkg from '@typescript-eslint/scope-manager';
import * as eslintScopePkg from 'eslint-scope';

import { getVisitorKeys, VISITOR_KEYS } from './visitor-keys.js';
import {
  COMMONJS_GLOBALS,
  ECMASCRIPT_GLOBALS,
  LATEST_ECMASCRIPT_VERSION,
} from './builtin-globals.js';
import type { GlobalAccess } from './types.js';

export type NormalizedGlobalAccess = 'readonly' | 'writable' | 'off';

export interface InlineGlobalEntry {
  readonly value: NormalizedGlobalAccess;
  readonly comments?: unknown[];
}

export interface PreparedConfigGlobals {
  readonly map: Readonly<Record<string, NormalizedGlobalAccess>>;
  readonly entries: ReadonlyArray<readonly [string, NormalizedGlobalAccess]>;
  readonly excludedEcmaNames: readonly string[];
}

export interface ApplyDeclaredGlobalsOptions {
  readonly ecmaVersion?: number | 'latest';
  readonly sourceType?: 'module' | 'script' | 'commonjs';
  readonly globals?: Record<string, GlobalAccess>;
  readonly preparedGlobals?: PreparedConfigGlobals;
  readonly inlineGlobals?: Readonly<Record<string, InlineGlobalEntry>>;
  readonly exportedVariables?: ReadonlySet<string> | readonly string[];
}

/** Subset of options accepted by both analyzers. */
export interface ScopeFactoryOptions {
  filePath: string;
  /** Optional overrides; sane defaults are used when missing. */
  sourceType?: 'module' | 'script' | 'commonjs';
  ecmaVersion?: number | 'latest';
  /**
   * `languageOptions.globals` from the user's flat-config — a map of
   * global names to ESLint-compatible access values. Used to seed the
   * scope-manager so user-declared globals don't false-positive `no-undef`
   * and similar rules.
   */
  globals?: Record<string, GlobalAccess>;
  /**
   * `languageOptions.parserOptions.ecmaFeatures.impliedStrict`. ESLint
   * v10 default is `false`; setting it `true` treats the source as if
   * it begins with `'use strict'`. Strict mode reserves additional
   * keywords (`yield` / `let` / `implements` ...) which affects scope
   * analysis. Without honouring the user setting, sourceType:'script'
   * legacy bundles get analysed as strict and rules like
   * `no-shadow-restricted-names` false-positive.
   */
  impliedStrict?: boolean;
  /**
   * `languageOptions.parserOptions.ecmaFeatures.globalReturn`. When
   * true (typical for Node CommonJS scripts that may contain top-level
   * `return`), eslint-scope wraps the Program in an implicit Function
   * scope, matching the runtime `(function(exports, require, module,
   * __filename, __dirname) { ... })` wrapper Node applies. Forwarded as
   * `nodejsScope` to eslint-scope.
   */
  globalReturn?: boolean;
  jsxPragma?: string | null;
  jsxFragmentName?: string | null;
  /**
   * Authoritative Go-projected selector between `@typescript-eslint/scope-manager`
   * (`true`) and `eslint-scope` (`false`). When omitted (standalone JS callers),
   * falls back to `shouldUseTsScopeManager(filePath)`.
   */
  useTsScope?: boolean;
  /**
   * Pre-resolved `@typescript-eslint/scope-manager` lib names projected by Go
   * so `getScope()` never reads `parserServices.program` or mirrors tsgo's
   * target-to-lib table in JS.
   */
  lib?: readonly string[];
}

const TS_EXT = new Set(['.ts', '.tsx', '.mts', '.cts']);

/**
 * Fallback extension check for standalone JS callers that do not pass Go's
 * authoritative `useTsScope` flag. Production runs receive `scope.typescript`
 * directly from Go (`scopeanalysis.ResolvePluginScope`).
 */
export function shouldUseTsScopeManager(filePath: string): boolean {
  const dot = filePath.lastIndexOf('.');
  if (dot < 0) return false;
  return TS_EXT.has(filePath.slice(dot).toLowerCase());
}

/**
 * Produce a thunk that, when called, runs scope analysis on `ast` and
 * returns the ScopeManager. Lazy by design: rules that don't call
 * `getScope()` never trigger the analysis pass. (The analyzers are top-level
 * static imports so they bundle into the worker; "lazy" here defers the
 * analysis work, not the module load.)
 */
export function makeScopeManagerFactory(
  ast: object,
  opts: ScopeFactoryOptions,
): () => unknown {
  let cached: unknown = null;
  let computed = false;
  return () => {
    if (computed) return cached;
    computed = true;
    cached = analyze(ast, opts);
    return cached;
  };
}

const EMPTY_PROGRAM_AST = {
  type: 'Program',
  body: [],
  sourceType: 'module',
  range: [0, 0],
  loc: {
    start: { line: 1, column: 0 },
    end: { line: 1, column: 0 },
  },
} as const;

type TsScopeAnalyzer = {
  readonly analyze: (ast: object, options?: object) => unknown;
};

const resolvedScopeLibCache = new Map<string, string | null>();

function isScopeManagerLibSupported(
  tsScope: TsScopeAnalyzer,
  name: string,
): boolean {
  try {
    tsScope.analyze(EMPTY_PROGRAM_AST, { lib: [name] });
    return true;
  } catch (err) {
    if (
      err instanceof Error &&
      err.message.startsWith('Invalid value for lib provided:')
    ) {
      return false;
    }
    throw err;
  }
}

function fallbackCandidatesForLib(name: string): readonly string[] {
  // Newer ES edition libs emitted by tsgo (e.g. ES2026 in v7.1+) may not yet
  // exist in the bundled @typescript-eslint/scope-manager table. Fall back to
  // the nearest supported edition/esnext lib until scope-manager catches up.
  const match = /^es(\d{4})(?:\.(.+))?$/.exec(name);
  if (match) {
    const year = Number(match[1]);
    const suffix = match[2];
    const candidates: string[] = [];
    if (suffix === undefined) {
      for (let y = year - 1; y >= 2020; y--) candidates.push(`es${y}`);
      candidates.push('esnext');
    } else if (suffix === 'full') {
      for (let y = year - 1; y >= 2020; y--) candidates.push(`es${y}.full`);
      candidates.push('esnext.full');
    } else {
      candidates.push(`esnext.${suffix}`);
      for (let y = year - 1; y >= 2020; y--) {
        candidates.push(`es${y}.${suffix}`);
      }
    }
    return candidates;
  }
  return [];
}

function resolveScopeManagerLibs(
  tsScope: TsScopeAnalyzer,
  libs: readonly string[] | undefined,
): string[] | undefined {
  if (libs === undefined) return undefined;
  const resolved: string[] = [];
  for (const raw of libs) {
    const name = raw.toLowerCase();
    let mapped = resolvedScopeLibCache.get(name);
    if (mapped === undefined) {
      if (isScopeManagerLibSupported(tsScope, name)) {
        mapped = name;
      } else {
        mapped = null;
        for (const candidate of fallbackCandidatesForLib(name)) {
          if (isScopeManagerLibSupported(tsScope, candidate)) {
            mapped = candidate;
            break;
          }
        }
      }
      resolvedScopeLibCache.set(name, mapped);
    }
    if (mapped !== null && !resolved.includes(mapped)) {
      resolved.push(mapped);
    }
  }
  return resolved;
}

function analyze(ast: object, opts: ScopeFactoryOptions): unknown {
  const ecmaVersion = normalizeEcmaVersion(opts.ecmaVersion);
  const useTsScope =
    opts.useTsScope !== undefined
      ? opts.useTsScope
      : shouldUseTsScopeManager(opts.filePath);
  if (useTsScope) {
    const tsScope = tsScopeManagerPkg as unknown as TsScopeAnalyzer;
    return tsScope.analyze(ast, {
      sourceType: opts.sourceType ?? 'module',
      // eslint-scope (the JS-side analyzer) auto-enables nodejsScope
      // when `sourceType === 'commonjs'` — see its `isImpliedStrict()`
      // which returns `nodejsScope || sourceType === 'commonjs'`.
      // ts-scope-manager has no such equivalence, so the same source
      // got `[global]` under .cts vs `[global, function]` under .cjs
      // (function wrapper). Route commonjs ⇒ globalReturn:true
      // ourselves here to keep TS and JS commonjs paths on the same
      // scope tree. Also forwards an explicit user-supplied
      // `globalReturn` — pre-fix the TS branch silently dropped it
      // entirely (the JS branch line ~169 honored it), breaking
      // sourceType:'script' + globalReturn:true on .ts/.tsx files.
      globalReturn:
        opts.globalReturn === true || opts.sourceType === 'commonjs',
      // ESLint v10 default is `false`. The previous hard-coded `true`
      // forced every sourceType:'script' file to be analysed as
      // strict, producing false-positives for `no-shadow-restricted-
      // names` and similar in legacy bundles.
      impliedStrict: opts.impliedStrict ?? false,
      jsxPragma: opts.jsxPragma,
      jsxFragmentName: opts.jsxFragmentName,
      lib: resolveScopeManagerLibs(tsScope, opts.lib),
    });
  }

  const eslintScope = eslintScopePkg as unknown as {
    analyze: (ast: object, options?: object) => EslintScopeManager;
  };
  // Share SourceCode's canonical lookup for caller-created nodes; enumerating
  // every property would follow parent backreferences and other metadata.
  return eslintScope.analyze(ast, {
    ecmaVersion,
    sourceType: opts.sourceType ?? 'module',
    // ESLint v10 default `false` — see jsdoc on ScopeFactoryOptions.
    impliedStrict: opts.impliedStrict ?? false,
    // `nodejsScope` wraps Program in an implicit Function scope when
    // the user set `parserOptions.ecmaFeatures.globalReturn: true` —
    // matches Node CJS runtime, where the file is wrapped in
    // `(function(exports, require, module, __filename, __dirname) {})`.
    // Required so top-level `return` / `arguments` / `this` resolve to
    // the Function scope rather than crashing scope analysis or
    // shifting `variableScope.type` for rules that check it.
    nodejsScope: opts.globalReturn === true,
    fallback: getVisitorKeys,
    childVisitorKeys: VISITOR_KEYS,
    // `opts.globals` is intentionally NOT passed here — neither eslint-scope
    // nor the TS analyzer takes globals at construct time, so both paths seed
    // them post-analysis via seedGlobals below.
  });
}

// Minimal shape of an eslint-scope Variable that the
// post-analyze resolution loop and downstream plugin rules read.
interface GlobalReference {
  identifier?: { name?: string; range?: readonly [number, number] };
  resolved?: unknown;
  isTypeReference?: boolean;
  isValueReference?: boolean;
}

interface SyntheticGlobal {
  name: string;
  defs: Array<{ isVariableDefinition?: boolean }>;
  identifiers: unknown[];
  references: GlobalReference[];
  writeable?: boolean;
  eslintImplicitGlobalSetting?: NormalizedGlobalAccess;
  eslintExplicitGlobal?: boolean;
  eslintExplicitGlobalComments?: unknown[];
  eslintUsed?: boolean;
  eslintExported?: boolean;
  scope: unknown;
  isTypeVariable?: boolean;
  isValueVariable?: boolean;
}

const syntheticGlobals = new WeakSet<object>();
const promotedTypeOnlyGlobals = new WeakSet<object>();

interface GlobalScopeLike {
  variables: SyntheticGlobal[];
  set?: Map<string, SyntheticGlobal>;
  through?: GlobalReference[];
}

function normalizeEcmaVersion(
  ecmaVersion: number | 'latest' | undefined,
): number {
  const resolvedVersion =
    ecmaVersion == null || ecmaVersion === 'latest'
      ? LATEST_ECMASCRIPT_VERSION
      : ecmaVersion;
  const latestEditionAlias = LATEST_ECMASCRIPT_VERSION - 2009;
  return resolvedVersion >= 6 && resolvedVersion <= latestEditionAlias
    ? resolvedVersion + 2009
    : resolvedVersion;
}

function isTypeScriptImplicitLibVariable(variable: SyntheticGlobal): boolean {
  return (
    !syntheticGlobals.has(variable) &&
    Object.hasOwn(variable, 'isTypeVariable') &&
    Object.hasOwn(variable, 'isValueVariable')
  );
}

function hasRuntimeDefinition(variable: SyntheticGlobal): boolean {
  return variable.defs.some(
    (definition) => definition.isVariableDefinition === true,
  );
}

function isTypeOnlySourceGlobal(variable: SyntheticGlobal): boolean {
  return (
    !syntheticGlobals.has(variable) &&
    !isTypeScriptImplicitLibVariable(variable) &&
    (promotedTypeOnlyGlobals.has(variable) ||
      (variable.defs.length > 0 &&
        !hasRuntimeDefinition(variable) &&
        variable.isTypeVariable === true &&
        variable.isValueVariable === false))
  );
}

function clearGlobalMode(variable: SyntheticGlobal): void {
  // The TS analyzer's ImplicitLibVariable eagerly carries readonly metadata.
  // Remove it when the value is outside ecmaVersion or explicitly off. A real
  // source value may remain resolved, but it must not masquerade as a builtin.
  Reflect.deleteProperty(variable, 'writeable');
  Reflect.deleteProperty(variable, 'eslintImplicitGlobalSetting');
  Reflect.deleteProperty(variable, 'eslintExplicitGlobal');
  Reflect.deleteProperty(variable, 'eslintExplicitGlobalComments');
}

function promoteTypeOnlySourceGlobal(variable: SyntheticGlobal): void {
  // Variable exposes isValueVariable through a getter, so assignment cannot
  // override it. An own, configurable value half models ScopeManager.addGlobals
  // and lets `off` later restore the original type-only getter semantics.
  Object.defineProperty(variable, 'isValueVariable', {
    configurable: true,
    enumerable: true,
    value: true,
    writable: true,
  });
  promotedTypeOnlyGlobals.add(variable);
}

function canResolveReference(
  variable: SyntheticGlobal,
  reference: GlobalReference,
): boolean {
  if (
    typeof variable.isTypeVariable !== 'boolean' ||
    typeof variable.isValueVariable !== 'boolean' ||
    (typeof reference.isTypeReference !== 'boolean' &&
      typeof reference.isValueReference !== 'boolean')
  ) {
    return true;
  }
  return (
    (reference.isTypeReference === true && variable.isTypeVariable) ||
    (reference.isValueReference === true && variable.isValueVariable)
  );
}

function restoreUnresolvedReferences(
  gs: GlobalScopeLike,
  variable: SyntheticGlobal,
  keepResolved: (reference: GlobalReference) => boolean,
): void {
  if (variable.references.length === 0) return;
  const through = gs.through ?? (gs.through = []);
  const retained: GlobalReference[] = [];
  let restored = 0;
  for (const reference of variable.references) {
    if (keepResolved(reference)) {
      retained.push(reference);
      continue;
    }
    reference.resolved = null;
    through.push(reference);
    restored++;
  }
  variable.references = retained;
  if (restored > 0 && through.length > 1) {
    through.sort(
      (a, b) =>
        (a.identifier?.range?.[0] ?? 0) - (b.identifier?.range?.[0] ?? 0),
    );
  }
}

function demoteTypeScriptValueGlobal(
  gs: GlobalScopeLike,
  variable: SyntheticGlobal,
): void {
  // A pure library type keeps its builtin identity when runtime globals change.
  if (
    variable.isTypeVariable &&
    !variable.isValueVariable &&
    variable.defs.length === 0
  )
    return;
  if (promotedTypeOnlyGlobals.has(variable)) {
    Reflect.deleteProperty(variable, 'isValueVariable');
    promotedTypeOnlyGlobals.delete(variable);
  } else {
    variable.isValueVariable = false;
  }
  clearGlobalMode(variable);
  restoreUnresolvedReferences(gs, variable, (reference) =>
    canResolveReference(variable, reference),
  );
}

/**
 * Add or update a synthetic global Variable in `globalScope`. Returns
 * the (newly created or existing) Variable.
 *
 * Mode is synced to `mode` for existing entries. ESLint's
 * apply-environments + apply-globals pipeline lets user globals
 * (`languageOptions.globals: { Array: 'writable' }`) override the
 * built-in mode flags layered earlier by `seedEcmaGlobals`. Pre-fix
 * `ensureGlobal` short-circuited on existing entries, so user-supplied
 * `'writable'` on a built-in like `Array` had no effect — rules such
 * as `no-global-assign` would then false-positive when the user
 * reassigned the global they had explicitly opted in to.
 *
 * Idempotent: calling twice with the same name + mode is a no-op
 * after the first call.
 */
function ensureGlobal(
  gs: GlobalScopeLike,
  name: string,
  mode: 'readonly' | 'writable',
): SyntheticGlobal {
  const existing = gs.set?.get(name);
  if (existing) {
    // TS type declarations share a namespace with runtime globals. If an
    // interface/type alias shadows a configured name, add only the value half;
    // a later `off` can remove it without disturbing type references.
    if (isTypeOnlySourceGlobal(existing)) {
      promoteTypeOnlySourceGlobal(existing);
    } else if (
      isTypeScriptImplicitLibVariable(existing) &&
      !hasRuntimeDefinition(existing)
    ) {
      existing.isValueVariable = true;
    }
    // ScopeManager.addGlobals preserves an existing source Variable but ESLint
    // still applies the configured mode. This matters when an ImplicitLibVariable
    // has merged with a runtime declaration: stale lib readonly metadata must
    // not defeat an explicit writable override.
    existing.writeable = mode === 'writable';
    existing.eslintImplicitGlobalSetting = mode;
    return existing;
  }
  const v: SyntheticGlobal = {
    name,
    defs: [],
    identifiers: [],
    references: [],
    writeable: mode === 'writable',
    eslintImplicitGlobalSetting: mode,
    scope: gs,
  };
  syntheticGlobals.add(v);
  gs.variables.push(v);
  gs.set?.set(name, v);
  return v;
}

/**
 * Walk `globalScope.through` (unresolved free references) and attach
 * each one whose name matches a global Variable to that variable's
 * `references` list, clearing it from `through`. This is what ESLint's
 * `lib/linter/apply-environments.js` does post-analyze — eslint-scope
 * itself never resolves cross-scope references against env-supplied
 * globals because it doesn't know about envs. Without this pass,
 * `globalScope.through` keeps every reference to a built-in (parseInt,
 * Array, etc.) as unresolved, and downstream tools like
 * `@eslint-community/eslint-utils`'s `ReferenceTracker` — which
 * iterates `variable.references` — see zero references and silently
 * skip every globally-tracked rule (unicorn's `prefer-number-properties`
 * et al). Empirically pinned via the combined-rules conformance suite.
 */
function resolveThroughReferences(gs: GlobalScopeLike): void {
  const through = gs.through;
  if (!through || through.length === 0) return;
  const remaining: typeof through = [];
  for (const ref of through) {
    const name = ref.identifier?.name;
    if (name == null) {
      remaining.push(ref);
      continue;
    }
    const v = gs.set?.get(name);
    if (v && canResolveReference(v, ref)) {
      v.references.push(ref);
      ref.resolved = v;
    } else {
      remaining.push(ref);
    }
  }
  through.length = 0;
  for (const r of remaining) through.push(r);
}

function disableGlobal(gs: GlobalScopeLike, name: string): void {
  // 'off' explicitly removes the runtime binding. A TypeScript lib entry
  // may also carry a type binding, so retain that half while restoring all
  // value references to `through`.
  const v = gs.set?.get(name);
  if (
    v &&
    (promotedTypeOnlyGlobals.has(v) ||
      (isTypeScriptImplicitLibVariable(v) && !hasRuntimeDefinition(v)))
  ) {
    demoteTypeScriptValueGlobal(gs, v);
  } else if (v && syntheticGlobals.has(v)) {
    restoreUnresolvedReferences(gs, v, () => false);
    const idx = gs.variables.indexOf(v);
    if (idx >= 0) gs.variables.splice(idx, 1);
    gs.set?.delete(name);
  } else if (v) {
    // `off` removes only the configured/global-object meaning. Source
    // declarations keep their value binding and references.
    if (isTypeScriptImplicitLibVariable(v) && hasRuntimeDefinition(v)) {
      v.isValueVariable = true;
    }
    clearGlobalMode(v);
  }
}

const BUILTIN_CONFIG_GLOBALS_CACHE_MAX = 32;
const FROZEN_GLOBALS_VARIANT_MAX = 8;
const builtinConfigGlobalsCache = new Map<string, PreparedConfigGlobals>();
const frozenGlobalsCache = new WeakMap<
  object,
  Map<string, PreparedConfigGlobals>
>();
const verifiedFrozenDataGlobals = new WeakSet<object>();
const rejectedFrozenGlobals = new WeakSet<object>();

function isCacheableFrozenDataGlobals(
  globals: Record<string, GlobalAccess>,
): boolean {
  if (verifiedFrozenDataGlobals.has(globals)) return true;
  if (rejectedFrozenGlobals.has(globals)) return false;
  if (utilTypes.isProxy(globals) || !Object.isFrozen(globals)) {
    return false;
  }
  const proto = Object.getPrototypeOf(globals);
  if (
    (proto !== Object.prototype && proto !== null) ||
    Object.getOwnPropertySymbols(globals).length !== 0
  ) {
    rejectedFrozenGlobals.add(globals);
    return false;
  }
  const names = Object.getOwnPropertyNames(globals);
  for (let i = 0; i < names.length; i++) {
    const desc = Object.getOwnPropertyDescriptor(globals, names[i]);
    if (!desc || desc.get !== undefined || desc.set !== undefined) {
      rejectedFrozenGlobals.add(globals);
      return false;
    }
  }
  verifiedFrozenDataGlobals.add(globals);
  return true;
}

function buildPreparedConfigGlobals(
  normalizedVersion: number,
  isCommonJs: boolean,
  globals: Record<string, GlobalAccess> | undefined,
): PreparedConfigGlobals {
  const configGlobals: Record<string, NormalizedGlobalAccess> =
    Object.create(null);
  const excludedEcmaNames: string[] = [];

  for (const [name, introducedIn] of ECMASCRIPT_GLOBALS) {
    if (introducedIn <= normalizedVersion) {
      configGlobals[name] = 'readonly';
    } else {
      excludedEcmaNames.push(name);
    }
  }
  if (isCommonJs) {
    for (const [name, access] of COMMONJS_GLOBALS) {
      configGlobals[name] = access;
    }
  }
  if (globals) {
    for (const [name, access] of Object.entries(globals)) {
      const mode = normalizeGlobalAccess(access);
      if (mode != null) {
        configGlobals[name] = mode;
      }
    }
  }

  const entries = Object.entries(configGlobals).map((pair) =>
    Object.freeze<[string, NormalizedGlobalAccess]>(pair),
  );
  Object.freeze(configGlobals);
  Object.freeze(entries);
  Object.freeze(excludedEcmaNames);
  return Object.freeze({
    map: configGlobals,
    entries,
    excludedEcmaNames,
  });
}

/**
 * Pre-normalize `(ecmaVersion, sourceType, languageOptions.globals)` into an
 * immutable table reusable across every file sharing that config context.
 * Memoizes empty-globals variants in a bounded map and frozen `globals` objects
 * in a `WeakMap` (mutable user objects are normalized fresh so mutations are
 * never masked).
 */
export function prepareConfigGlobals(
  ecmaVersion?: number | 'latest',
  sourceType?: 'module' | 'script' | 'commonjs',
  globals?: Record<string, GlobalAccess>,
): PreparedConfigGlobals {
  const normalizedVersion = normalizeEcmaVersion(ecmaVersion);
  const isCommonJs = sourceType === 'commonjs';
  const variantKey = `${normalizedVersion}:${isCommonJs ? 1 : 0}`;

  if (!globals) {
    let cached = builtinConfigGlobalsCache.get(variantKey);
    if (!cached) {
      if (builtinConfigGlobalsCache.size >= BUILTIN_CONFIG_GLOBALS_CACHE_MAX) {
        const oldest = builtinConfigGlobalsCache.keys().next().value;
        if (oldest !== undefined) builtinConfigGlobalsCache.delete(oldest);
      }
      cached = buildPreparedConfigGlobals(
        normalizedVersion,
        isCommonJs,
        undefined,
      );
      builtinConfigGlobalsCache.set(variantKey, cached);
    }
    return cached;
  }

  if (isCacheableFrozenDataGlobals(globals)) {
    let byVariant = frozenGlobalsCache.get(globals);
    let cached = byVariant?.get(variantKey);
    if (!cached) {
      cached = buildPreparedConfigGlobals(
        normalizedVersion,
        isCommonJs,
        globals,
      );
      if (!byVariant) {
        byVariant = new Map();
        frozenGlobalsCache.set(globals, byVariant);
      } else if (byVariant.size >= FROZEN_GLOBALS_VARIANT_MAX) {
        const oldest = byVariant.keys().next().value;
        if (oldest !== undefined) byVariant.delete(oldest);
      }
      byVariant.set(variantKey, cached);
    }
    return cached;
  }

  return buildPreparedConfigGlobals(normalizedVersion, isCommonJs, globals);
}

/**
 * Apply effective globals (ECMAScript version defaults, CommonJS defaults,
 * flat-config `languageOptions.globals`, and file-level `/* global ... *\/`
 * declarations) to `scopeManager.globalScope` in a single pass before
 * resolving `through` references — mirroring ESLint v10's
 * `applyLanguageOptions` + `applyInlineConfig` + `addDeclaredGlobals`.
 *
 * Resolving after the effective map is finalized ensures disabled globals
 * (`'off'`) never temporarily resolve and reorder `globalScope.through`, and
 * inline `/* global ... *\/` declarations override CommonJS/config defaults.
 */
export function applyDeclaredGlobals(
  scopeManager: unknown,
  options: ApplyDeclaredGlobalsOptions = {},
): void {
  if (!scopeManager) return;
  const sm = scopeManager as { globalScope?: GlobalScopeLike };
  const gs = sm.globalScope;
  if (!gs) return;

  let configGlobals: Record<string, NormalizedGlobalAccess>;
  let excludedEcmaNames: readonly string[];
  let cachedEntries:
    ReadonlyArray<readonly [string, NormalizedGlobalAccess]> | undefined;

  if (options.preparedGlobals) {
    configGlobals = options.preparedGlobals.map;
    excludedEcmaNames = options.preparedGlobals.excludedEcmaNames;
    cachedEntries = options.preparedGlobals.entries;
  } else if (
    !options.globals ||
    isCacheableFrozenDataGlobals(options.globals)
  ) {
    const prepared = prepareConfigGlobals(
      options.ecmaVersion,
      options.sourceType,
      options.globals,
    );
    configGlobals = prepared.map;
    excludedEcmaNames = prepared.excludedEcmaNames;
    cachedEntries = prepared.entries;
  } else {
    // Fast per-file overlay on top of the cached builtin ECMAScript/CommonJS
    // base: avoids allocating `[name, access]` tuples or calling `Object.freeze`
    // on one-shot per-file `globals` maps while still reading dynamic getters
    // and `rule.create(ctx)` mutations fresh.
    const builtin = prepareConfigGlobals(
      options.ecmaVersion,
      options.sourceType,
      undefined,
    );
    configGlobals = Object.assign(Object.create(null), builtin.map);
    excludedEcmaNames = builtin.excludedEcmaNames;
    const rawGlobals = options.globals;
    const rawKeys = Object.keys(rawGlobals);
    for (let i = 0; i < rawKeys.length; i++) {
      const name = rawKeys[i];
      const mode = normalizeGlobalAccess(rawGlobals[name]);
      if (mode != null) {
        configGlobals[name] = mode;
      }
    }
  }

  const inlineGlobals = options.inlineGlobals;
  const inlineEntries = inlineGlobals
    ? Object.entries(inlineGlobals)
    : undefined;

  if (!inlineEntries || inlineEntries.length === 0) {
    for (let i = 0; i < excludedEcmaNames.length; i++) {
      const name = excludedEcmaNames[i];
      const effective = configGlobals[name];
      if (effective === 'readonly' || effective === 'writable') continue;
      const variable = gs.set?.get(name);
      if (!variable || !isTypeScriptImplicitLibVariable(variable)) continue;
      if (hasRuntimeDefinition(variable)) {
        variable.isValueVariable = true;
        clearGlobalMode(variable);
      } else {
        demoteTypeScriptValueGlobal(gs, variable);
      }
    }

    if (cachedEntries !== undefined) {
      for (let i = 0; i < cachedEntries.length; i++) {
        const [name, mode] = cachedEntries[i];
        if (mode === 'off') {
          disableGlobal(gs, name);
          continue;
        }
        const variable = ensureGlobal(gs, name, mode);
        variable.eslintImplicitGlobalSetting = mode;
        variable.eslintExplicitGlobal = false;
        variable.eslintExplicitGlobalComments = undefined;
      }
    } else {
      const names = Object.keys(configGlobals);
      for (let i = 0; i < names.length; i++) {
        const name = names[i];
        const mode = configGlobals[name];
        if (mode === 'off') {
          disableGlobal(gs, name);
          continue;
        }
        const variable = ensureGlobal(gs, name, mode);
        variable.eslintImplicitGlobalSetting = mode;
        variable.eslintExplicitGlobal = false;
        variable.eslintExplicitGlobalComments = undefined;
      }
    }
  } else {
    const effectiveGlobals: Record<string, NormalizedGlobalAccess> =
      Object.assign(Object.create(null), configGlobals);
    for (const [name, entry] of inlineEntries) {
      effectiveGlobals[name] = entry.value;
    }

    for (let i = 0; i < excludedEcmaNames.length; i++) {
      const name = excludedEcmaNames[i];
      const effective = effectiveGlobals[name];
      if (effective === 'readonly' || effective === 'writable') continue;
      const variable = gs.set?.get(name);
      if (!variable || !isTypeScriptImplicitLibVariable(variable)) continue;
      if (hasRuntimeDefinition(variable)) {
        variable.isValueVariable = true;
        clearGlobalMode(variable);
      } else {
        demoteTypeScriptValueGlobal(gs, variable);
      }
    }

    for (const [name, mode] of Object.entries(effectiveGlobals)) {
      if (mode === 'off') {
        disableGlobal(gs, name);
        continue;
      }
      const variable = ensureGlobal(gs, name, mode);
      const implicitSetting = configGlobals[name];
      if (implicitSetting !== undefined) {
        variable.eslintImplicitGlobalSetting = implicitSetting;
      } else {
        Reflect.deleteProperty(variable, 'eslintImplicitGlobalSetting');
      }
      const inlineEntry =
        inlineGlobals && Object.hasOwn(inlineGlobals, name)
          ? inlineGlobals[name]
          : undefined;
      variable.eslintExplicitGlobal = Boolean(inlineEntry);
      variable.eslintExplicitGlobalComments = inlineEntry?.comments;
    }
  }

  resolveThroughReferences(gs);

  if (options.exportedVariables) {
    for (const name of options.exportedVariables) {
      const variable = gs.set?.get(name);
      if (variable) {
        variable.eslintUsed = true;
        variable.eslintExported = true;
      }
    }
  }
}

/**
 * Seed the ECMAScript globals selected by `languageOptions.ecmaVersion` into
 * the global scope as `readonly` Variables. The versioned table is generated
 * from Go's native-rule source of truth so native rules and community plugins
 * see the same language globals. User `languageOptions.globals` are layered on
 * afterward and may override or disable them.
 *
 * Idempotent: calling twice doesn't duplicate entries.
 */
export function seedEcmaGlobals(
  scopeManager: unknown,
  ecmaVersion: number | 'latest' = 'latest',
  sourceType?: 'module' | 'script' | 'commonjs',
): void {
  applyDeclaredGlobals(scopeManager, { ecmaVersion, sourceType });
}

/**
 * Seed user-supplied globals from `languageOptions.globals` into the
 * scope manager's global scope. Layered on top of `seedEcmaGlobals`
 * so user-declared globals override the built-ins' mode flags (e.g.
 * a project declaring `Array: 'writable'` lifts the readonly default).
 *
 * Both `eslint-scope` and `@typescript-eslint/scope-manager` expose
 * `globalScope.variables` and `globalScope.set` (the latter is a Map
 * of name → Variable).
 *
 * Typically called by the SourceCode builder right after the factory's
 * analyze() returns.
 */
export function seedGlobals(
  scopeManager: unknown,
  globals: Record<string, GlobalAccess> | undefined,
): void {
  if (!scopeManager) return;
  const sm = scopeManager as { globalScope?: GlobalScopeLike };
  const gs = sm.globalScope;
  if (!gs) return;
  if (!globals) {
    resolveThroughReferences(gs);
    return;
  }

  for (const [name, access] of Object.entries(globals)) {
    const mode = normalizeGlobalAccess(access);
    if (mode == null) continue;
    if (mode === 'off') {
      disableGlobal(gs, name);
      continue;
    }
    ensureGlobal(gs, name, mode);
  }
  resolveThroughReferences(gs);
}

export function normalizeGlobalAccess(
  access: boolean | string | null | undefined,
): NormalizedGlobalAccess | undefined {
  switch (access) {
    case true:
    case 'true':
    case 'writable':
    case 'writeable':
      return 'writable';
    case false:
    case null:
    case 'false':
    case 'readonly':
    case 'readable':
      return 'readonly';
    case 'off':
      return 'off';
    default:
      // Config validation rejects unknown values before plugin execution.
      // Keep the scope boundary defensive so a runtime value that bypassed
      // validation cannot become an invalid eslintImplicitGlobalSetting.
      return undefined;
  }
}
