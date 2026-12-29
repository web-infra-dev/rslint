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
import type { GlobalAccess, GlobalsConfig } from './types.js';

export type NormalizedGlobalAccess = 'readonly' | 'writable' | 'off';

export interface InlineGlobalEntry {
  readonly value: NormalizedGlobalAccess;
  readonly comments?: unknown[];
}

export interface ApplyDeclaredGlobalsOptions {
  readonly ecmaVersion?: number | 'latest';
  readonly sourceType?: 'module' | 'script' | 'commonjs';
  readonly globals?: Record<string, GlobalAccess>;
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

// Only editions that introduce a builtin need distinct tables. This bounds
// the cache by the language catalog, including for arbitrary version numbers.
const editions = [
  ...new Set(ECMASCRIPT_GLOBALS.map(([, version]) => version)),
].sort((a, b) => b - a);
interface BuiltinGlobals {
  readonly key: string;
  map: Record<string, NormalizedGlobalAccess>;
  names: string[];
  excluded: string[];
}
const builtinTables = new Map<string, BuiltinGlobals>();

// Worker-interned `languageOptions.globals` objects received via structured
// clone from Go are plain data with no getters/proxies. Registering them here
// lets `applyDeclaredGlobals` cache the merged `{ map, names }` table keyed by
// `(editionKey, globalsRef)` and automatically GC it when the worker drops it.
const internedGlobals = new WeakSet<object>();
const mergedConfigGlobalsCache = new WeakMap<
  object,
  Map<
    string,
    {
      readonly map: Record<string, NormalizedGlobalAccess>;
      readonly names: readonly string[];
    }
  >
>();

interface CowGlobalsState {
  readonly backing: GlobalsConfig;
  mutated: GlobalsConfig | undefined;
}

const cowGlobalsStates = new WeakMap<object, CowGlobalsState>();

/**
 * Mark an immutable worker-interned `languageOptions.globals` object as safe
 * for `(ecmaVersion, isCommonJS, globalsRef)` pre-merged globals caching.
 * Never call on arbitrary user-supplied objects that may be mutated or carry
 * accessor getters.
 */
export function markInternedGlobals(globals: object): void {
  internedGlobals.add(globals);
}

/**
 * Wrap a worker-private interned `languageOptions.globals` object in an
 * ECMA-262-compliant Copy-On-Write Proxy for one file lint:
 * - Zero-copy reads delegate to the worker-private `backing` object so
 *   `applyDeclaredGlobals` hits the cached pre-merged globals table in O(1).
 * - First mutating operation (`set`, `defineProperty`, `deleteProperty`,
 *   `setPrototypeOf`, `preventExtensions`) materializes a file-local shallow
 *   copy onto the Proxy's target and records it in `state.mutated`, isolating
 *   the shared interned object across files/configs and making `scope-factory`
 *   read the file-local mutated copy on subsequent `getScope()` calls.
 */
export function createCopyOnWriteGlobals(
  backing: GlobalsConfig,
): GlobalsConfig {
  internedGlobals.add(backing);
  const backingProto: unknown = Object.getPrototypeOf(backing);
  if (
    (backingProto !== Object.prototype && backingProto !== null) ||
    !Object.isExtensible(backing)
  ) {
    // Non-extensible or unusual-prototype backing objects cannot safely sit
    // behind a lazy empty target without risking Proxy invariant errors;
    // return an eager file-local copy instead.
    const copy: GlobalsConfig =
      backingProto === null
        ? (Object.create(null) as GlobalsConfig)
        : Object.create(backingProto as object);
    Object.defineProperties(copy, Object.getOwnPropertyDescriptors(backing));
    return copy;
  }
  const target: GlobalsConfig =
    backingProto === null ? (Object.create(null) as GlobalsConfig) : {};
  const state: CowGlobalsState = { backing, mutated: undefined };
  const materialize = (): GlobalsConfig => {
    if (state.mutated === undefined) {
      Object.defineProperties(
        target,
        Object.getOwnPropertyDescriptors(backing),
      );
      state.mutated = target;
    }
    return state.mutated;
  };
  const proxy: GlobalsConfig = new Proxy(target, {
    get(_t, prop, receiver) {
      const cur = state.mutated ?? backing;
      return Reflect.get(cur, prop, receiver === proxy ? cur : receiver);
    },
    has(_t, prop) {
      return Reflect.has(state.mutated ?? backing, prop);
    },
    ownKeys() {
      return Reflect.ownKeys(state.mutated ?? backing);
    },
    getOwnPropertyDescriptor(_t, prop) {
      return Reflect.getOwnPropertyDescriptor(state.mutated ?? backing, prop);
    },
    getPrototypeOf() {
      return Reflect.getPrototypeOf(state.mutated ?? backing);
    },
    isExtensible() {
      return Reflect.isExtensible(state.mutated ?? backing);
    },
    set(_t, prop, value, receiver) {
      const local = materialize();
      return Reflect.set(
        local,
        prop,
        value,
        receiver === proxy ? local : receiver,
      );
    },
    defineProperty(_t, prop, descriptor) {
      return Reflect.defineProperty(materialize(), prop, descriptor);
    },
    deleteProperty(_t, prop) {
      return Reflect.deleteProperty(materialize(), prop);
    },
    setPrototypeOf(_t, proto) {
      return Reflect.setPrototypeOf(materialize(), proto);
    },
    preventExtensions() {
      return Reflect.preventExtensions(materialize());
    },
  });
  cowGlobalsStates.set(proxy, state);
  return proxy;
}

function isOwnEnumerable(obj: object, name: string): boolean {
  return Object.prototype.propertyIsEnumerable.call(obj, name);
}

function builtinGlobals(version: number, commonjs: boolean): BuiltinGlobals {
  const edition = editions.find((v) => v <= version) ?? 0;
  const key = `${edition}:${commonjs}`;
  const cached = builtinTables.get(key);
  if (cached) return cached;
  const map: Record<string, NormalizedGlobalAccess> = Object.create(null);
  const excluded: string[] = [];
  for (const [name, introduced] of ECMASCRIPT_GLOBALS) {
    if (introduced <= edition) map[name] = 'readonly';
    else excluded.push(name);
  }
  if (commonjs) {
    for (const [name, access] of COMMONJS_GLOBALS) map[name] = access;
  }
  const table = { key, map, names: Object.keys(map), excluded };
  builtinTables.set(key, table);
  return table;
}

function copyBuiltinGlobals(builtin: BuiltinGlobals) {
  // Reuse the edition's key list when a file first overrides a builtin.
  const globals: Record<string, NormalizedGlobalAccess> = Object.create(null);
  for (const name of builtin.names) globals[name] = builtin.map[name];
  return globals;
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

  const builtin = builtinGlobals(
    normalizeEcmaVersion(options.ecmaVersion),
    options.sourceType === 'commonjs',
  );
  let configGlobals = builtin.map;
  let configNames: readonly string[] | undefined = builtin.names;
  const rawUserGlobals = options.globals;
  if (rawUserGlobals) {
    const cowState = cowGlobalsStates.get(rawUserGlobals);
    const userGlobals =
      cowState !== undefined
        ? (cowState.mutated ?? cowState.backing)
        : rawUserGlobals;
    if (internedGlobals.has(userGlobals)) {
      let byEdition = mergedConfigGlobalsCache.get(userGlobals);
      let cached = byEdition?.get(builtin.key);
      if (!cached) {
        const merged = copyBuiltinGlobals(builtin);
        for (const name in userGlobals) {
          if (!isOwnEnumerable(userGlobals, name)) continue;
          const mode = normalizeGlobalAccess(userGlobals[name]);
          if (mode == null) continue;
          merged[name] = mode;
        }
        cached = { map: merged, names: Object.keys(merged) };
        if (!byEdition) {
          byEdition = new Map();
          mergedConfigGlobalsCache.set(userGlobals, byEdition);
        }
        byEdition.set(builtin.key, cached);
      }
      configGlobals = cached.map;
      configNames = cached.names;
    } else {
      for (const name in userGlobals) {
        if (!isOwnEnumerable(userGlobals, name)) continue;
        const mode = normalizeGlobalAccess(userGlobals[name]);
        if (mode == null) continue;
        if (configGlobals === builtin.map) {
          configGlobals = copyBuiltinGlobals(builtin);
          configNames = undefined;
        }
        configGlobals[name] = mode;
      }
    }
  }

  let effectiveGlobals = configGlobals;
  let effectiveNames: readonly string[] | undefined = configNames;
  const inlineGlobals = options.inlineGlobals;
  if (inlineGlobals) {
    let copied = false;
    for (const name in inlineGlobals) {
      if (!isOwnEnumerable(inlineGlobals, name)) continue;
      if (!copied) {
        copied = true;
        effectiveGlobals =
          configGlobals === builtin.map
            ? copyBuiltinGlobals(builtin)
            : Object.assign(Object.create(null), configGlobals);
        effectiveNames = undefined;
      }
      effectiveGlobals[name] = inlineGlobals[name].value;
    }
  }

  for (const name of builtin.excluded) {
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

  const names = effectiveNames ?? Object.keys(effectiveGlobals);
  for (const name of names) {
    const mode = effectiveGlobals[name];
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
