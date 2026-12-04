/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
// cspell:ignore jsxfrag jsximportsource jsxruntime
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
 * TypeScript parser services select the TS analyzer even in JS files.
 * Otherwise selection is by file extension. languageOptions can override globals
 * (forwarded per-file in the wire request's `languageOptions`, which Go
 * computes via `GetConfigForFile`).
 */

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
  ECMASCRIPT_GLOBALS,
  LATEST_ECMASCRIPT_VERSION,
} from './builtin-globals.js';
import type { GlobalAccess } from './types.js';

type NormalizedGlobalAccess = 'readonly' | 'writable' | 'off';

export interface ScopeCompilerOptions {
  readonly jsx?: number;
  readonly jsxFactory?: string;
  readonly jsxFragmentFactory?: string;
  readonly jsxImportSource?: string;
  readonly reactNamespace?: string;
  readonly lib?: readonly string[];
  readonly target?: number;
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
  /**
   * Optional raw source text used to inspect leading TypeScript JSX pragmas
   * (`@jsxRuntime`, `@jsxImportSource`, `@jsx`, `@jsxFrag`) so JS ESLint
   * plugins share the same JSX runtime resolution as native Go rules.
   */
  sourceText?: string;
  jsxPragma?: string | null;
  jsxFragmentName?: string | null;
  /**
   * Force the TypeScript scope analyzer even for `.js`/`.jsx` files (e.g.
   * when TypeScript parserServices are attached).
   */
  useTsScope?: boolean;
  /**
   * Snapshot of compiler options read eagerly from `parserServices.program`
   * so lazy `getScope()` calls never depend on a live type-service client.
   */
  compilerOptions?: ScopeCompilerOptions;
  parserServices?: {
    program?: {
      getCompilerOptions(): ScopeCompilerOptions;
    } | null;
  };
}

const TS_EXT = new Set(['.ts', '.tsx', '.mts', '.cts']);

/**
 * Returns true when the file should be analyzed by the TS scope-manager.
 * Uses the literal extension; we intentionally don't sniff content to
 * keep this O(1) — if a file is named `.js` but contains TS syntax, that's
 * a parser problem, not a scope-manager-selection problem.
 */
export function shouldUseTsScopeManager(filePath: string): boolean {
  const dot = filePath.lastIndexOf('.');
  if (dot < 0) return false;
  return TS_EXT.has(filePath.slice(dot));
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

function analyze(ast: object, opts: ScopeFactoryOptions): unknown {
  const ecmaVersion = normalizeEcmaVersion(opts.ecmaVersion);
  const program = opts.parserServices?.program;
  const hasTsParserServices =
    opts.useTsScope === true ||
    program !== undefined ||
    opts.compilerOptions !== undefined;
  if (shouldUseTsScopeManager(opts.filePath) || hasTsParserServices) {
    const compiler = opts.compilerOptions ?? program?.getCompilerOptions();
    const tsScope = tsScopeManagerPkg as unknown as {
      analyze: (ast: object, options?: object) => unknown;
    };
    const jsxOptions = resolveJsxScopeOptions(
      compiler,
      opts.sourceText,
      hasTsParserServices,
    );
    const scopeManager = tsScope.analyze(ast, {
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
      jsxPragma:
        opts.jsxPragma !== undefined ? opts.jsxPragma : jsxOptions.jsxPragma,
      jsxFragmentName:
        opts.jsxFragmentName !== undefined
          ? opts.jsxFragmentName
          : jsxOptions.jsxFragmentName,
      lib: compiler && scopeLibs(compiler.lib, compiler.target),
    });
    return scopeManager;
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

// Matches TypeScript's ScriptTarget numeric enum (ES2015=2 .. ES2025=12, ESNext=99).
// Kept local so scope-factory never reaches into @rslint/api internals.
export const TARGET_DEFAULT_LIB: Readonly<Record<number, string>> = {
  2: 'es6',
  3: 'es2016.full',
  4: 'es2017.full',
  5: 'es2018.full',
  6: 'es2019.full',
  7: 'es2020.full',
  8: 'es2021.full',
  9: 'es2022.full',
  10: 'es2023.full',
  11: 'es2024.full',
  12: 'es2025.full',
  99: 'esnext.full',
};

function scopeLibs(
  files: readonly string[] | undefined,
  target = 12,
): string[] {
  if (files)
    return files.flatMap(
      (file) =>
        /lib\.(.+)\.d\.[cm]?ts$/.exec(file.toLowerCase())?.slice(1) ?? [],
    );
  return [TARGET_DEFAULT_LIB[target] ?? 'lib'];
}

// Minimal shape of an eslint-scope Variable that the
// post-analyze resolution loop and downstream plugin rules read.
interface GlobalReference {
  identifier?: { name?: string };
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
  eslintImplicitGlobalSetting?: 'readonly' | 'writable';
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
  for (const reference of variable.references) {
    if (keepResolved(reference)) {
      retained.push(reference);
      continue;
    }
    reference.resolved = null;
    through.push(reference);
  }
  variable.references = retained;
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
): void {
  if (!scopeManager) return;
  const sm = scopeManager as { globalScope?: GlobalScopeLike };
  const gs = sm.globalScope;
  if (!gs) return;

  const normalizedVersion = normalizeEcmaVersion(ecmaVersion);
  // The project library owns host globals such as URL. ecmaVersion governs
  // only ECMAScript globals, and explicit languageOptions.globals apply last.
  for (const [name, introducedIn] of ECMASCRIPT_GLOBALS) {
    if (introducedIn <= normalizedVersion) {
      ensureGlobal(gs, name, 'readonly');
      continue;
    }
    const variable = gs.set?.get(name);
    if (!variable || !isTypeScriptImplicitLibVariable(variable)) continue;
    if (hasRuntimeDefinition(variable)) {
      variable.isValueVariable = true;
      clearGlobalMode(variable);
    } else {
      demoteTypeScriptValueGlobal(gs, variable);
    }
  }
  resolveThroughReferences(gs);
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
    // Even with no user globals, we still want the resolution pass
    // (in case `seedEcmaGlobals` already ran but new `through` refs
    // appeared, or the caller chose to skip the ECMA seed).
    resolveThroughReferences(gs);
    return;
  }

  for (const [name, access] of Object.entries(globals)) {
    const mode = normalizeGlobalAccess(access);
    if (mode == null) continue;
    if (mode === 'off') {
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
        // Restore any references that `seedEcmaGlobals` previously
        // moved from `gs.through` onto this Variable. Without this,
        // every ref is left dangling on a deleted Variable —
        // `Variable.references[]` still points at it, `ref.resolved`
        // still references it, but the Variable itself is no longer
        // in any scope. Plugin rules that walk
        // `globalScope.variables` to find name='Array' see nothing
        // AND plugins that walk `globalScope.through` for unresolved
        // refs ALSO see nothing — `Array.from(...)` becomes invisible
        // to every reference-tracking rule (`unicorn/prefer-number-
        // properties`, `@typescript-eslint/no-unnecessary-type-
        // assertion`, etc.). The semantically correct behavior for
        // `{ Array: 'off' }` is "pretend Array isn't a known
        // identifier" — i.e. its refs become unresolved-throughs,
        // exactly the state they'd be in if seedEcmaGlobals had
        // never added the Variable to begin with.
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
      continue;
    }
    ensureGlobal(gs, name, mode);
  }
  resolveThroughReferences(gs);
}

function normalizeGlobalAccess(
  access: GlobalAccess,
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

// Matches TypeScript's JsxEmit numeric enum values (ReactJSX=4, ReactJSXDev=5).
const JSX_EMIT_REACT_JSX = 4;
const JSX_EMIT_REACT_JSX_DEV = 5;

const JSX_ID_START_RE = /^[\p{ID_Start}$_]$/u;
const JSX_ID_CONTINUE_RE = /^[\p{ID_Continue}$\u200C\u200D]$/u;

interface LeadingJsxPragmas {
  jsx?: string;
  jsxfrag?: string;
  jsximportsource?: string;
  jsxruntime?: string;
}

function resolveJsxScopeOptions(
  compiler: ScopeCompilerOptions | undefined,
  sourceText: string | undefined,
  hasTsParserServices: boolean,
): { jsxPragma: string | null; jsxFragmentName: string | null } {
  const pragmas = parseLeadingJsxPragmas(sourceText);
  const isAutomatic =
    pragmas.jsxruntime !== 'classic' &&
    (compiler?.jsx === JSX_EMIT_REACT_JSX ||
      compiler?.jsx === JSX_EMIT_REACT_JSX_DEV ||
      Boolean(compiler?.jsxImportSource) ||
      pragmas.jsximportsource !== undefined ||
      pragmas.jsxruntime === 'automatic');
  if (isAutomatic) {
    return { jsxPragma: null, jsxFragmentName: null };
  }

  const namespace = parseJsxFactoryRoot(compiler?.reactNamespace) ?? 'React';
  const factoryPragma = parseJsxFactoryRoot(pragmas.jsx);
  let factory: string;
  if (factoryPragma !== undefined) {
    factory = factoryPragma;
  } else if (compiler?.jsxFactory) {
    // When `jsxFactory` is specified (even if unparseable), TypeScript ignores
    // `reactNamespace` (TS5053) and falls back to `"React"`.
    factory = parseJsxFactoryRoot(compiler.jsxFactory) ?? 'React';
  } else {
    factory = namespace;
  }

  let fragment: string | null;
  if (pragmas.jsxfrag !== undefined) {
    fragment = parseJsxFactoryRoot(pragmas.jsxfrag) ?? null;
  } else if (compiler?.jsxFragmentFactory) {
    fragment = parseJsxFactoryRoot(compiler.jsxFragmentFactory) ?? null;
  } else if (!hasTsParserServices && factoryPragma === undefined) {
    // TypeScript files on the ordinary CLI historically use Fragment when no
    // TypeScript parserServices or `@jsx` pragma are present.
    fragment = 'Fragment';
  } else {
    fragment = null;
  }
  if (fragment === null && factory !== namespace) {
    // Under classic emit without an explicit fragment factory, TypeScript
    // emits `factory(<namespace>.Fragment, null)`.
    fragment = namespace;
  }
  return { jsxPragma: factory, jsxFragmentName: fragment };
}

function parseHexDigit(ch: number): number {
  if (ch >= 0x30 && ch <= 0x39) return ch - 0x30;
  if (ch >= 0x41 && ch <= 0x46) return ch - 0x41 + 10;
  if (ch >= 0x61 && ch <= 0x66) return ch - 0x61 + 10;
  return -1;
}

function readEntityIdentChar(
  raw: string,
  pos: number,
): { cp: number; next: number } | undefined {
  const len = raw.length;
  if (pos >= len) return undefined;
  if (raw.charCodeAt(pos) === 0x5c /* '\\' */) {
    if (pos + 1 >= len || raw.charCodeAt(pos + 1) !== 0x75 /* 'u' */) {
      return undefined;
    }
    if (pos + 2 < len && raw.charCodeAt(pos + 2) === 0x7b /* '{' */) {
      let cur = pos + 3;
      let cp = 0;
      let digits = 0;
      while (cur < len && raw.charCodeAt(cur) !== 0x7d /* '}' */) {
        const d = parseHexDigit(raw.charCodeAt(cur));
        if (d < 0) return undefined;
        cp = cp * 16 + d;
        if (cp > 0x10ffff) return undefined;
        digits++;
        cur++;
      }
      if (digits === 0 || cur >= len || raw.charCodeAt(cur) !== 0x7d) {
        return undefined;
      }
      return { cp, next: cur + 1 };
    }
    if (pos + 6 > len) return undefined;
    let cp = 0;
    for (let i = pos + 2; i < pos + 6; i++) {
      const d = parseHexDigit(raw.charCodeAt(i));
      if (d < 0) return undefined;
      cp = cp * 16 + d;
    }
    return { cp, next: pos + 6 };
  }
  const cp = raw.codePointAt(pos);
  if (cp === undefined) return undefined;
  return { cp, next: pos + (cp > 0xffff ? 2 : 1) };
}

function skipEntityTrivia(raw: string, pos: number): number {
  const len = raw.length;
  while (pos < len) {
    while (pos < len && isTsWhitespace(raw.charCodeAt(pos))) {
      pos++;
    }
    if (pos + 1 >= len || raw.charCodeAt(pos) !== 0x2f /* '/' */) {
      break;
    }
    const next = raw.charCodeAt(pos + 1);
    if (next === 0x2f /* '/' */) {
      pos += 2;
      while (pos < len && !isLineBreak(raw.charCodeAt(pos))) {
        pos++;
      }
      continue;
    }
    if (next === 0x2a /* '*' */) {
      const end = raw.indexOf('*/', pos + 2);
      if (end < 0) return -1;
      pos = end + 2;
      continue;
    }
    break;
  }
  return pos;
}

function scanEntityIdentifier(
  raw: string,
  pos: number,
): { text: string; next: number } | undefined {
  const first = readEntityIdentChar(raw, pos);
  if (!first) return undefined;
  const firstChar = String.fromCodePoint(first.cp);
  if (!JSX_ID_START_RE.test(firstChar)) return undefined;

  let text = firstChar;
  let cur = first.next;
  const len = raw.length;
  while (cur < len) {
    if (raw.charCodeAt(cur) === 0x5c /* '\\' */) {
      const escaped = readEntityIdentChar(raw, cur);
      if (!escaped) return undefined;
      const ch = String.fromCodePoint(escaped.cp);
      if (!JSX_ID_CONTINUE_RE.test(ch)) return undefined;
      text += ch;
      cur = escaped.next;
      continue;
    }
    const cp = raw.codePointAt(cur);
    if (cp === undefined) break;
    const ch = String.fromCodePoint(cp);
    if (!JSX_ID_CONTINUE_RE.test(ch)) break;
    text += ch;
    cur += cp > 0xffff ? 2 : 1;
  }
  return { text, next: cur };
}

/**
 * Parse a TypeScript dotted entity name (matching `ParseIsolatedEntityName`)
 * and return its root identifier, supporting whitespace, inline comments, and
 * Unicode escapes.
 */
function parseJsxFactoryRoot(raw?: string): string | undefined {
  if (!raw) return undefined;
  let pos = skipEntityTrivia(raw, 0);
  if (pos < 0 || pos >= raw.length) return undefined;
  const first = scanEntityIdentifier(raw, pos);
  if (!first) return undefined;
  pos = first.next;
  while (true) {
    pos = skipEntityTrivia(raw, pos);
    if (pos < 0) return undefined;
    if (pos >= raw.length) return first.text;
    if (raw.charCodeAt(pos) !== 0x2e /* '.' */) return undefined;
    pos = skipEntityTrivia(raw, pos + 1);
    if (pos < 0 || pos >= raw.length) return undefined;
    const part = scanEntityIdentifier(raw, pos);
    if (!part) return undefined;
    pos = part.next;
  }
}

function isLineBreak(ch: number): boolean {
  return ch === 0x0a || ch === 0x0d || ch === 0x2028 || ch === 0x2029;
}

function isTsWhitespace(ch: number): boolean {
  return (
    ch === 0x20 ||
    ch === 0x09 ||
    ch === 0x0b ||
    ch === 0x0c ||
    ch === 0x85 ||
    ch === 0xa0 ||
    ch === 0x200b ||
    ch === 0xfeff ||
    isLineBreak(ch) ||
    (ch > 0x7f && /\s/.test(String.fromCharCode(ch)))
  );
}

/**
 * Extract leading block-comment JSX pragmas (`@jsx`, `@jsxFrag`,
 * `@jsxImportSource`, `@jsxRuntime`), mirroring TypeScript's
 * `getCommentPragmas` + `extractPragmas` so JS plugins match Go rules.
 */
function parseLeadingJsxPragmas(sourceText?: string): LeadingJsxPragmas {
  const pragmas: LeadingJsxPragmas = {};
  if (!sourceText) return pragmas;

  let pos = 0;
  const len = sourceText.length;
  // Match tsgo's `iterateCommentRanges`: shebang is only recognized at offset 0
  // before skipping leading BOM / whitespace.
  if (
    len >= 2 &&
    sourceText.charCodeAt(0) === 0x23 &&
    sourceText.charCodeAt(1) === 0x21
  ) {
    pos = 2;
    while (pos < len && !isLineBreak(sourceText.charCodeAt(pos))) {
      pos++;
    }
  }

  while (pos < len) {
    while (pos < len && isTsWhitespace(sourceText.charCodeAt(pos))) {
      pos++;
    }
    if (pos + 1 >= len || sourceText.charCodeAt(pos) !== 0x2f /* '/' */) {
      break;
    }
    const next = sourceText.charCodeAt(pos + 1);
    if (next === 0x2f /* '/' */) {
      pos += 2;
      while (pos < len && !isLineBreak(sourceText.charCodeAt(pos))) {
        pos++;
      }
      continue;
    }
    if (next === 0x2a /* '*' */) {
      const end = sourceText.indexOf('*/', pos + 2);
      const body =
        end >= 0 ? sourceText.slice(pos + 2, end) : sourceText.slice(pos + 2);
      extractBlockCommentJsxPragmas(body, pragmas);
      if (end < 0) break;
      pos = end + 2;
      continue;
    }
    break;
  }

  return pragmas;
}

function skipPragmaBlanks(text: string, pos: number): number {
  const len = text.length;
  while (pos < len) {
    const ch = text.charCodeAt(pos);
    if (ch !== 0x20 && ch !== 0x09) break;
    pos++;
  }
  return pos;
}

function skipPragmaNonBlanks(text: string, pos: number): number {
  const len = text.length;
  while (pos < len) {
    const ch = text.charCodeAt(pos);
    if (ch === 0x20 || ch === 0x09 || ch === 0x0d || ch === 0x0a) break;
    pos++;
  }
  return pos;
}

function extractBlockCommentJsxPragmas(
  body: string,
  pragmas: LeadingJsxPragmas,
): void {
  let pos = 0;
  const len = body.length;
  while (pos < len) {
    const at = body.indexOf('@', pos);
    if (at < 0) break;
    const namePos = at + 1;
    const nameEnd = skipPragmaNonBlanks(body, namePos);
    if (nameEnd === namePos) {
      pos = namePos;
      continue;
    }
    let lineEnd = at;
    while (lineEnd < len && !isLineBreak(body.charCodeAt(lineEnd))) {
      lineEnd++;
    }
    const pragmaName = body.slice(namePos, nameEnd).toLowerCase();
    if (
      pragmaName === 'jsx' ||
      pragmaName === 'jsxfrag' ||
      pragmaName === 'jsximportsource' ||
      pragmaName === 'jsxruntime'
    ) {
      const argStart = skipPragmaBlanks(body, nameEnd);
      const argEnd = skipPragmaNonBlanks(body, argStart);
      if (argEnd > argStart) {
        pragmas[pragmaName] = body.slice(argStart, argEnd);
      }
    }
    pos = lineEnd;
  }
}
