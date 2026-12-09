/**
 * Regression tests pinning that user-supplied
 * `languageOptions.parserOptions.ecmaFeatures.*` flags actually reach
 * the scope analyzer — pre-fix the runner hard-coded `impliedStrict: true`
 * and silently dropped `globalReturn`, so:
 *
 *   - sourceType:'script' files were always analysed strict, producing
 *     spurious shadow / restricted-name diagnostics on legitimate
 *     non-strict code.
 *   - Node CJS scripts (top-level `return`) had no Function wrapper, so
 *     `variableScope.type` for top-level bindings was 'global' instead
 *     of 'function' — broke `no-unused-vars` and any rule that walks
 *     the scope chain.
 *
 * The tests probe the resulting `ScopeManager` directly via a stub
 * plugin that reads `ctx.sourceCode.scopeManager`.
 */
import { describe, test, expect } from 'rstack/test';
import { builtinRules } from 'eslint/use-at-your-own-risk';

import { lintFile } from '../../eslint-plugin/project-frame.js';
import { lintFile as runLintFile } from '../../../../rslint/src/eslint-plugin/linter/ecma-language-plugin.js';
import type { LoadedPlugins } from '../../../../rslint/src/eslint-plugin/plugin/plugin-loader.js';
import type { RuleContext } from '../../../../rslint/src/eslint-plugin/linter/context.js';
import type { ESTreeNode } from '../../../../rslint/src/languages/js/types.js';
import {
  makeScopeManagerFactory,
  seedEcmaGlobals,
  seedGlobals,
  shouldUseTsScopeManager,
} from '../../../../rslint/src/languages/js/scope-factory.js';
import { projectFrame, projectSyntax } from './project-frame.js';

interface Probe {
  globalScopeType?: string;
  variableScopeTypeForTopVar?: string;
  childScopeTypes?: string[];
}

function makeProbePlugin(observed: Probe): LoadedPlugins {
  return {
    plugins: [],
    rules: new Map<string, unknown>([
      [
        'stub/scope-probe',
        {
          meta: { name: 'scope-probe' },
          create(ctx: RuleContext) {
            return {
              Program(node: unknown) {
                const sm = ctx.sourceCode.scopeManager as {
                  globalScope: {
                    type: string;
                    childScopes: Array<{ type: string }>;
                    variables: Array<{ name: string }>;
                  };
                  acquire: (n: unknown) => {
                    type: string;
                    variableScope?: { type: string };
                  } | null;
                };
                observed.globalScopeType = sm.globalScope.type;
                observed.childScopeTypes = sm.globalScope.childScopes.map(
                  (c) => c.type,
                );
                const programScope = sm.acquire(node);
                if (programScope?.variableScope) {
                  observed.variableScopeTypeForTopVar =
                    programScope.variableScope.type;
                }
              },
            };
          },
        },
      ],
    ]),
  };
}

function baseReq(text: string) {
  return {
    filePath: 'probe.js',
    text,
    rules: { 'stub/scope-probe': { options: [] } },
    collectFixes: false,
    suggestionsMode: 'off' as const,
  };
}

test('JS scope fallback visits synthetic children without following parent links', () => {
  const ast = projectSyntax('wrapper.js', 'external;', 'script').ast;
  const statement = (ast.body as ESTreeNode[])[0];
  const identifier = statement.expression as ESTreeNode;
  const wrapper: ESTreeNode = {
    type: 'SyntheticWrapper',
    range: [...identifier.range],
    loc: identifier.loc,
    expression: identifier,
    parent: statement,
  };
  statement.expression = wrapper;
  identifier.parent = wrapper;

  const manager = makeScopeManagerFactory(ast, {
    filePath: 'wrapper.js',
    sourceType: 'script',
  })() as {
    globalScope: { through: Array<{ identifier: ESTreeNode }> };
  };
  expect(manager.globalScope.through.map((ref) => ref.identifier)).toEqual([
    identifier,
  ]);
});

describe('scope-factory: globalReturn forwards to eslint-scope nodejsScope', () => {
  test('sourceType:script + globalReturn:true → Program is wrapped in a Function scope', () => {
    const probe: Probe = {};
    const loaded = makeProbePlugin(probe);

    const result = lintFile(
      {
        ...baseReq('var topVar = 1;\nreturn topVar;\n'),
        languageOptions: {
          sourceType: 'script',
          parserOptions: {
            ecmaFeatures: { globalReturn: true },
          },
        },
      },
      loaded,
    );

    // Pre-fix: globalReturn dropped on the floor, eslint-scope sees no
    // `nodejsScope: true`, top-level `return` either errors out or
    // resolves to module scope. Post-fix: eslint-scope wraps Program
    // in a Function scope, child of globalScope.
    expect(result.parseError).toBeUndefined();
    expect(probe.globalScopeType).toBe('global');
    // The wrapper Function scope is the immediate child of global.
    expect(probe.childScopeTypes).toContain('function');
  });

  test('sourceType:script + globalReturn:false (default) → NO Function wrapper', () => {
    // Counterpart: confirm we didn't accidentally always enable nodejsScope.
    // top-level `return` is invalid here, so use code without it.
    const probe: Probe = {};
    const loaded = makeProbePlugin(probe);

    lintFile(
      {
        ...baseReq('var topVar = 1;\n'),
        languageOptions: {
          sourceType: 'script',
          // ecmaFeatures omitted entirely
        },
      },
      loaded,
    );

    expect(probe.globalScopeType).toBe('global');
    // No function wrapper: every child of globalScope should be a
    // non-function scope (block / catch / class etc., but typically
    // empty for `var topVar = 1;`).
    expect(probe.childScopeTypes ?? []).not.toContain('function');
  });
});

describe('scope-factory: impliedStrict forwards to scope analyzers', () => {
  // The behaviour difference between impliedStrict true/false is subtle
  // in pure scope analysis (most strict-mode constraints are parser-
  // level). The robust proof here is: the parameter REACHES the
  // analyzer. We pin this by checking that strict-only reserved
  // identifiers (e.g. `package`) are accepted as parameter binding
  // names without a parse error in the non-strict path.

  test('sourceType:script + impliedStrict:false (default) → `package` usable as parameter', () => {
    const probe: Probe = {};
    const loaded = makeProbePlugin(probe);

    const result = lintFile(
      {
        ...baseReq('function go(package) { return package; }\n'),
        languageOptions: {
          sourceType: 'script',
          // impliedStrict omitted — defaults to v10's false
        },
      },
      loaded,
    );

    // Without strict, `package` is a valid identifier — no parser /
    // scope error.
    expect(result.parseError).toBeUndefined();
  });

  test('user impliedStrict:true is accepted (does not crash analyzer)', () => {
    const probe: Probe = {};
    const loaded = makeProbePlugin(probe);

    const result = lintFile(
      {
        ...baseReq('"use strict";\nfunction foo() { return 1; }\n'),
        languageOptions: {
          sourceType: 'script',
          parserOptions: {
            ecmaFeatures: { impliedStrict: true },
          },
        },
      },
      loaded,
    );

    // With explicit strict + impliedStrict, analyzer must still
    // process the file. Pin no crash and that scope analysis
    // produced a valid global scope.
    expect(result.parseError).toBeUndefined();
    expect(probe.globalScopeType).toBe('global');
  });
});

// ── P2 #12 — seedGlobals 'off' restores references ────────────────

describe("scope-factory: globals: { name: 'off' } restores refs to gs.through", () => {
  test("'Array': 'off' leaves Array references in globalScope.through (unresolved)", () => {
    // Pre-fix: `seedEcmaGlobals` moved Array refs onto the synthetic
    // Variable; then `seedGlobals('off')` deleted the Variable but
    // left its `.references[]` array intact. Refs were stranded —
    // not on any Variable accessible from the scope, AND no longer
    // in `gs.through`. ReferenceTracker / `iterateGlobalReferences`
    // -style plugin walks found zero Array references, breaking
    // every rule that depended on them.

    interface Probe {
      hasArrayVar?: boolean;
      throughNames?: string[];
    }
    const observed: Probe = {};

    const loaded: LoadedPlugins = {
      plugins: [],
      rules: new Map<string, unknown>([
        [
          'stub/probe',
          {
            meta: { name: 'probe' },
            create(ctx: RuleContext) {
              return {
                Program() {
                  const sm = ctx.sourceCode.scopeManager as {
                    globalScope: {
                      variables: Array<{ name: string }>;
                      through: Array<{ identifier?: { name?: string } }>;
                    };
                  };
                  observed.hasArrayVar = sm.globalScope.variables.some(
                    (v) => v.name === 'Array',
                  );
                  observed.throughNames = sm.globalScope.through
                    .map((r) => r.identifier?.name)
                    .filter((n): n is string => typeof n === 'string');
                },
              };
            },
          },
        ],
      ]),
    };

    lintFile(
      {
        filePath: 'probe.js',
        text: 'const a = Array.from([]);\nconst b = Array.of(1);\n',
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off' as const,
        languageOptions: {
          sourceType: 'module',
          globals: { Array: 'off' },
        },
      },
      loaded,
    );

    // Variable was removed.
    expect(observed.hasArrayVar).toBe(false);
    // BUT — and this is the post-fix contract — the references that
    // were initially resolved to the now-deleted Array Variable are
    // now back in `gs.through`. ReferenceTracker style walks see them.
    expect(observed.throughNames).toEqual(
      expect.arrayContaining(['Array']) as never,
    );
  });
});

describe('scope-factory: global access aliases', () => {
  interface GlobalProbeVariable {
    name: string;
    defs?: Array<{ isVariableDefinition?: boolean }>;
    writeable?: boolean;
    eslintImplicitGlobalSetting?: 'readonly' | 'writable';
    references: Array<{ resolved?: unknown }>;
  }

  function makeScopeManager() {
    const variables: GlobalProbeVariable[] = [];
    const set = new Map<string, GlobalProbeVariable>();
    return {
      variables,
      set,
      scopeManager: { globalScope: { variables, set, through: [] } },
    };
  }

  test('normalizes every legal writable and readonly alias', () => {
    const { variables, set, scopeManager } = makeScopeManager();

    seedGlobals(scopeManager, {
      writableBoolean: true,
      writableString: 'true',
      writable: 'writable',
      writeable: 'writeable',
      readonlyBoolean: false,
      readonlyString: 'false',
      readonly: 'readonly',
      readable: 'readable',
      nullReadonly: null,
      offDisabled: 'off',
    });

    const expectedModes = {
      writableBoolean: 'writable',
      writableString: 'writable',
      writable: 'writable',
      writeable: 'writable',
      readonlyBoolean: 'readonly',
      readonlyString: 'readonly',
      readonly: 'readonly',
      readable: 'readonly',
      nullReadonly: 'readonly',
    } as const;
    for (const [name, mode] of Object.entries(expectedModes)) {
      const variable = set.get(name);
      expect(variable?.writeable).toBe(mode === 'writable');
      expect(variable?.eslintImplicitGlobalSetting).toBe(mode);
    }

    expect(set.has('offDisabled')).toBe(false);
    expect(variables).toHaveLength(Object.keys(expectedModes).length);
    for (const variable of variables) {
      expect(['readonly', 'writable']).toContain(
        variable.eslintImplicitGlobalSetting,
      );
    }
  });

  test('null keeps an existing global readonly while off removes it', () => {
    const { set, scopeManager } = makeScopeManager();
    seedEcmaGlobals(scopeManager);
    expect(set.has('Array')).toBe(true);
    expect(set.has('Object')).toBe(true);

    seedGlobals(scopeManager, { Array: null, Object: 'off' });

    expect(set.get('Array')?.writeable).toBe(false);
    expect(set.get('Array')?.eslintImplicitGlobalSetting).toBe('readonly');
    expect(set.has('Object')).toBe(false);
  });

  test('configured modes apply without removing source declarations', () => {
    const { variables, set, scopeManager } = makeScopeManager();
    const lexical: GlobalProbeVariable = {
      name: 'Array',
      defs: [{ isVariableDefinition: true }],
      writeable: false,
      references: [],
    };
    variables.push(lexical);
    set.set('Array', lexical);

    seedGlobals(scopeManager, { Array: 'writable' });
    expect(set.get('Array')).toBe(lexical);
    expect(lexical.writeable).toBe(true);
    expect(lexical.eslintImplicitGlobalSetting).toBe('writable');

    seedGlobals(scopeManager, { Array: 'off' });
    expect(set.get('Array')).toBe(lexical);
    expect(variables).toContain(lexical);
    expect(lexical).not.toHaveProperty('writeable');
    expect(lexical).not.toHaveProperty('eslintImplicitGlobalSetting');
  });
});

describe('scope-factory: Go-projected scope options', () => {
  function referenceCountFor(
    code: string,
    bindingName: string,
    options: {
      filePath?: string;
      useTsScope?: boolean;
      jsxPragma?: string | null;
      jsxFragmentName?: string | null;
      lib?: readonly string[];
    } = {},
  ): number {
    const filePath = options.filePath ?? 'view.tsx';
    const ast = projectSyntax(filePath, code, 'module').ast;
    const manager = makeScopeManagerFactory(ast, {
      filePath,
      sourceType: 'module',
      useTsScope: options.useTsScope,
      jsxPragma: options.jsxPragma,
      jsxFragmentName: options.jsxFragmentName,
      lib: options.lib,
    })() as {
      globalScope: {
        childScopes: Array<{
          set: Map<string, { references: unknown[] }>;
        }>;
      };
    };
    const moduleScope = manager.globalScope.childScopes[0];
    return moduleScope?.set.get(bindingName)?.references.length ?? -1;
  }

  test('explicit jsxPragma / jsxFragmentName from Go control implicit JSX references', () => {
    const reactCode =
      "import React from 'react';\nexport const el = <div />;\n";
    expect(
      referenceCountFor(reactCode, 'React', {
        jsxPragma: null,
        jsxFragmentName: null,
      }),
    ).toBe(0);

    const customCode =
      "import { h, Frag } from 'preact';\nexport const el = <><div /></>;\n";
    expect(
      referenceCountFor(customCode, 'h', {
        jsxPragma: 'h',
        jsxFragmentName: 'Frag',
      }),
    ).toBe(1);
    expect(
      referenceCountFor(customCode, 'Frag', {
        jsxPragma: 'h',
        jsxFragmentName: 'Frag',
      }),
    ).toBe(1);
  });

  test('lintFile forwards Go-projected scope (typescript, JSX pragma/fragment, lib) without opening program', () => {
    const probeScope = (opts: {
      filePath: string;
      frameFilePath?: string;
      code: string;
      tsESTree?: boolean;
      omitTypeServices?: boolean;
      scope?: {
        readonly typescript?: boolean;
        readonly jsxPragma?: string | null;
        readonly jsxFragment?: string | null;
        readonly lib?: readonly string[];
      };
      bindingName?: string;
    }) => {
      let programReads = 0;
      const observed: {
        hasURL?: boolean;
        hasRecord?: boolean;
        bindingRefs?: number;
        globalScopeType?: string;
      } = {};
      const plugins: LoadedPlugins = {
        plugins: [],
        rules: new Map<string, unknown>([
          [
            'stub/scope-probe',
            {
              meta: { name: 'scope-probe' },
              create(ctx: RuleContext) {
                return {
                  Program(node: ESTreeNode) {
                    const sm = ctx.sourceCode.getScope(node) as unknown as {
                      type: string;
                      set: Map<string, unknown>;
                      childScopes: Array<{
                        set: Map<string, { references: unknown[] }>;
                      }>;
                    };
                    observed.globalScopeType = sm.type;
                    observed.hasURL = sm.set.has('URL');
                    observed.hasRecord = sm.set.has('Record');
                    if (opts.bindingName) {
                      observed.bindingRefs =
                        sm.childScopes[0]?.set.get(opts.bindingName)?.references
                          .length ?? -1;
                    }
                  },
                };
              },
            },
          ],
        ]),
      };
      const dummyBinding = {
        generation: 1,
        sourceFileName: opts.filePath,
      } as never;
      const result = runLintFile(
        {
          filePath: opts.filePath,
          frame: projectFrame(
            opts.frameFilePath ?? opts.filePath,
            opts.code,
            'module',
            opts.tsESTree,
          ),
          typeServices: opts.omitTypeServices
            ? undefined
            : {
                session: 's1',
                binding: dummyBinding,
              },
          scope: opts.scope,
          rules: { 'stub/scope-probe': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
        },
        plugins,
        () => ({
          get program() {
            programReads++;
            throw new Error('getScope() must not open parserServices.program');
          },
        }),
      );
      expect(result.parseError).toBeUndefined();
      expect(result.ruleErrors).toBeUndefined();
      return { programReads, ...observed };
    };

    // Automatic JSX (.tsx) omits jsxPragma/jsxFragment => disabled (0 React refs), zero program reads.
    expect(
      probeScope({
        filePath: 'view.tsx',
        code: "import React from 'react';\nexport const el = <div />;\n",
        scope: { typescript: true, lib: ['es2022', 'dom'] },
        bindingName: 'React',
      }),
    ).toEqual({
      programReads: 0,
      globalScopeType: 'global',
      hasURL: true,
      hasRecord: true,
      bindingRefs: 0,
    });

    // Classic JSX with custom pragma/fragment.
    expect(
      probeScope({
        filePath: 'view.tsx',
        code: "import { h, Frag } from 'preact';\nexport const el = <><div /></>;\n",
        scope: {
          typescript: true,
          jsxPragma: 'h',
          jsxFragment: 'Frag',
          lib: ['es2022'],
        },
        bindingName: 'Frag',
      }),
    ).toEqual({
      programReads: 0,
      globalScopeType: 'global',
      hasURL: false,
      hasRecord: true,
      bindingRefs: 1,
    });

    // Typed .ts with es2022 only: zero program reads, Record present, DOM URL absent.
    expect(
      probeScope({
        filePath: 'probe.ts',
        code: 'export const x = 1;\n',
        scope: { typescript: true, lib: ['es2022'] },
      }),
    ).toEqual({
      programReads: 0,
      globalScopeType: 'global',
      hasURL: false,
      hasRecord: true,
    });

    // Typed .js with explicit empty lib `[]`: zero program reads, TS scope with no lib vars.
    expect(
      probeScope({
        filePath: 'probe.js',
        code: 'export const identity = (value) => value;\n',
        tsESTree: true,
        scope: { typescript: true, lib: [] },
      }),
    ).toEqual({
      programReads: 0,
      globalScopeType: 'global',
      hasURL: false,
      hasRecord: false,
    });

    // Non-standard extension parsed by Go as TypeScript: Go's scope.typescript=true wins without TS_EXT.
    expect(
      probeScope({
        filePath: 'virtual-script',
        frameFilePath: 'virtual-script.ts',
        code: 'export const x = 1;\n',
        tsESTree: true,
        scope: { typescript: true, lib: ['es2022'] },
      }),
    ).toEqual({
      programReads: 0,
      globalScopeType: 'global',
      hasURL: false,
      hasRecord: true,
    });

    // Plain JS projected by Go (`scope: {}`) selects eslint-scope even with .ts path override.
    expect(
      probeScope({
        filePath: 'plain.ts',
        frameFilePath: 'plain.js',
        code: 'export const x = 1;\n',
        scope: {},
      }),
    ).toEqual({
      programReads: 0,
      globalScopeType: 'global',
      hasURL: false,
      hasRecord: false,
    });

    // When `req.scope` is present without `req.typeServices`, `parserServices.program` is still never read.
    expect(
      probeScope({
        filePath: 'probe.ts',
        code: 'export const x = 1;\n',
        omitTypeServices: true,
        scope: { typescript: true, lib: ['es2022'] },
      }),
    ).toEqual({
      programReads: 0,
      globalScopeType: 'global',
      hasURL: false,
      hasRecord: true,
    });
  });

  test('shouldUseTsScopeManager matches TS extensions case-insensitively', () => {
    for (const filePath of [
      'a.ts',
      'a.tsx',
      'a.mts',
      'a.cts',
      'a.d.ts',
      'A.D.TS',
      'A.TS',
      'App.TSX',
      'mod.MTS',
      'mod.CTS',
    ]) {
      expect(shouldUseTsScopeManager(filePath)).toBe(true);
    }
    for (const filePath of [
      'a.js',
      'a.jsx',
      'a.mjs',
      'a.cjs',
      'A.JS',
      'App.JSX',
      'A.MJS',
      'A.CJS',
      '/dir.ts/file',
      'noext',
    ]) {
      expect(shouldUseTsScopeManager(filePath)).toBe(false);
    }
  });

  test('standalone makeScopeManagerFactory and syntax-only lintFile keep JS files on eslint-scope and TS files on TS scope', () => {
    const code =
      'export const identity = (value) => value;\nexport const Example = class {};\n';
    const jsAst = projectSyntax('probe.js', code, 'module').ast;
    const jsManager = makeScopeManagerFactory(jsAst, {
      filePath: 'probe.js',
      sourceType: 'module',
    })() as {
      globalScope: {
        type: string;
        set: Map<string, { isTypeVariable?: boolean }>;
      };
    };
    expect(jsManager.globalScope.type).toBe('global');
    // eslint-scope leaves globalScope empty before seedEcmaGlobals; TS scope populates lib variables.
    expect(jsManager.globalScope.set.size).toBe(0);

    const tsAst = projectSyntax('probe.ts', code, 'module').ast;
    const tsManager = makeScopeManagerFactory(tsAst, {
      filePath: 'probe.ts',
      sourceType: 'module',
    })() as {
      globalScope: {
        type: string;
        set: Map<string, { isTypeVariable?: boolean }>;
      };
    };
    expect(tsManager.globalScope.type).toBe('global');
    expect(tsManager.globalScope.set.get('Array')?.isTypeVariable).toBe(true);

    const probe: Probe = {};
    const result = runLintFile(
      {
        filePath: 'probe.js',
        frame: projectFrame('probe.js', code, 'module'),
        rules: { 'stub/scope-probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      makeProbePlugin(probe),
      () => ({ program: null }),
    );
    expect(result.parseError).toBeUndefined();
    expect(result.ruleErrors).toBeUndefined();
    expect(probe.globalScopeType).toBe('global');
  });

  test('Go-projected scope libs accept canonical tsgo libs, honor empty/noLib lists, and never touch parserServices.program', () => {
    const tsAst = projectSyntax(
      'probe.ts',
      'export const x = 1;\n',
      'module',
    ).ast;

    // Empty lib list (Go-projected `noLib: true` or explicit `lib: []`)
    // yields zero TypeScript standard-lib bindings (only scope-manager's
    // built-in `const` type-assertion marker remains).
    const noLibManager = makeScopeManagerFactory(tsAst, {
      filePath: 'probe.ts',
      sourceType: 'module',
      useTsScope: true,
      lib: [],
    })() as {
      globalScope: {
        set: Map<string, unknown>;
      };
    };
    expect([...noLibManager.globalScope.set.keys()]).toEqual(['const']);
    expect(noLibManager.globalScope.set.has('Array')).toBe(false);
    expect(noLibManager.globalScope.set.has('URL')).toBe(false);

    // Every canonical edge lib produced by Go's tsoptions.GetLibFileName /
    // GetDefaultLibFileName (including TS 7.1 ES2026 libs) is accepted by
    // scope-factory without throwing.
    const edgeLibs = [
      'lib',
      'es6',
      'es2025.full',
      'es2026',
      'es2026.full',
      'es2026.array',
      'es2026.collection',
      'es2026.error',
      'es2026.iterator',
      'es2026.json',
      'es2026.math',
      'es2026.typedarrays',
      'esnext.full',
      'esnext.disposable',
      'esnext.temporal',
      'esnext.modulesource',
      'dom',
      'webworker',
      'decorators',
      'decorators.legacy',
    ] as const;
    for (const libName of edgeLibs) {
      const manager = makeScopeManagerFactory(tsAst, {
        filePath: 'probe.ts',
        sourceType: 'module',
        useTsScope: true,
        lib: [libName],
      })() as {
        globalScope: { type: string; set: Map<string, unknown> };
      };
      expect(manager.globalScope.type).toBe('global');
      if (libName === 'es2026.full') {
        expect(manager.globalScope.set.has('Array')).toBe(true);
        expect(manager.globalScope.set.has('URL')).toBe(true);
      }
    }

    // End-to-end lintFile with Go-projected `scope` uses Go's JSX and lib
    // decisions directly and never touches `parserServices.program`.
    const code = [
      "import React from 'react'",
      'export const el = <div />',
      "export const url = new URL('https://example.org')",
      '',
    ].join('\n');

    let observedReactRefs = -1;
    let urlInThrough = true;
    let urlInGlobalScope = false;

    const inspectPlugin: LoadedPlugins = {
      plugins: [],
      rules: new Map<string, unknown>([
        [
          'stub/inspect',
          {
            meta: { type: 'problem' as const, schema: [] },
            create(context: RuleContext) {
              return {
                Program(node: unknown) {
                  const scope = context.sourceCode.getScope(
                    node as ESTreeNode,
                  ) as {
                    variables: Array<{ name: string; references: unknown[] }>;
                    childScopes?: Array<{
                      variables: Array<{
                        name: string;
                        references: unknown[];
                      }>;
                    }>;
                    through?: Array<{ identifier?: { name?: string } }>;
                    set?: Map<string, unknown>;
                  };
                  const moduleScope = scope.childScopes?.[0] ?? scope;
                  const reactVar =
                    moduleScope.variables.find((v) => v.name === 'React') ??
                    scope.variables.find((v) => v.name === 'React');
                  observedReactRefs = reactVar?.references.length ?? -1;
                  urlInGlobalScope = scope.set?.has('URL') === true;
                  urlInThrough =
                    scope.through?.some(
                      (ref) => ref.identifier?.name === 'URL',
                    ) === true;
                },
              };
            },
          },
        ],
      ]),
    };

    let programAccesses = 0;
    const poisonedServices = () => ({
      get program() {
        programAccesses++;
        throw new Error('getScope must not read parserServices.program');
      },
    });

    const domResult = runLintFile(
      {
        filePath: 'App.tsx',
        frame: projectFrame('App.tsx', code, 'module'),
        scope: {
          typescript: true,
          jsxPragma: null,
          jsxFragment: null,
          lib: ['es2022', 'dom'],
        },
        rules: { 'stub/inspect': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      inspectPlugin,
      poisonedServices,
    );
    expect(domResult.parseError).toBeUndefined();
    expect(domResult.ruleErrors).toBeUndefined();
    expect(programAccesses).toBe(0);
    expect(observedReactRefs).toBe(0);
    expect(urlInGlobalScope).toBe(true);
    expect(urlInThrough).toBe(false);

    const noLibResult = runLintFile(
      {
        filePath: 'App.tsx',
        frame: projectFrame('App.tsx', code, 'module'),
        scope: {
          typescript: true,
          jsxPragma: null,
          jsxFragment: null,
          lib: [],
        },
        rules: { 'stub/inspect': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      inspectPlugin,
      poisonedServices,
    );
    expect(noLibResult.parseError).toBeUndefined();
    expect(noLibResult.ruleErrors).toBeUndefined();
    expect(programAccesses).toBe(0);
    expect(observedReactRefs).toBe(0);
    expect(urlInGlobalScope).toBe(false);
    expect(urlInThrough).toBe(true);
  });

  test('lintFile honors Go-projected scope for core ESLint rules and keeps lazy parserServices.program cold', () => {
    const filePath = '/virtual/view.tsx';
    const text =
      "import React from 'react';\nexport const el = <div />;\nexport const url = new URL('https://example.org');\n";
    const frame = projectFrame(filePath, text, 'module', true);
    const plugins: LoadedPlugins = {
      plugins: [],
      rules: new Map<string, unknown>([
        ['probe/no-unused-vars', builtinRules.get('no-unused-vars')],
        ['probe/no-undef', builtinRules.get('no-undef')],
      ]),
    };

    let programAccesses = 0;
    const coldServices = () => ({
      get program() {
        programAccesses++;
        throw new Error('lintFile scope setup must keep Program probes cold');
      },
    });

    // 1. Go-projected automatic JSX + ['es2022', 'dom']: flags unused React, allows URL, never reads program.
    const withDom = runLintFile(
      {
        filePath,
        frame,
        scope: { typescript: true, lib: ['es2022', 'dom'] },
        rules: {
          'probe/no-unused-vars': { options: [] },
          'probe/no-undef': { options: [] },
        },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      plugins,
      coldServices,
    );
    expect(withDom.parseError).toBeUndefined();
    expect(withDom.ruleErrors).toBeUndefined();
    expect(programAccesses).toBe(0);
    expect(withDom.diagnostics.map((d) => d.message)).toEqual([
      "'React' is defined but never used.",
    ]);

    // 2. Go-projected noLib (`lib: []`): flags unused React AND undefined URL, never reads program.
    const withoutLibs = runLintFile(
      {
        filePath,
        frame,
        scope: { typescript: true, lib: [] },
        rules: {
          'probe/no-unused-vars': { options: [] },
          'probe/no-undef': { options: [] },
        },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      plugins,
      coldServices,
    );
    expect(withoutLibs.parseError).toBeUndefined();
    expect(withoutLibs.ruleErrors).toBeUndefined();
    expect(programAccesses).toBe(0);
    expect(withoutLibs.diagnostics.map((d) => d.message)).toEqual([
      "'React' is defined but never used.",
      "'URL' is not defined.",
    ]);

    // 3. Even when `scope` is omitted with worker typeServices, `lintFile` keeps
    //    `parserServices.program` cold and deferred `getScope()` stays usable.
    let capturedSourceCode:
      { ast: ESTreeNode; getScope: (node: ESTreeNode) => unknown } | undefined;
    const capturePlugins: LoadedPlugins = {
      plugins: [],
      rules: new Map<string, unknown>([
        [
          'probe/capture',
          {
            meta: { type: 'problem' as const, schema: [] },
            create(ctx: RuleContext) {
              capturedSourceCode = ctx.sourceCode as unknown as {
                ast: ESTreeNode;
                getScope: (node: ESTreeNode) => unknown;
              };
              return {};
            },
          },
        ],
      ]),
    };
    const coldProbe = runLintFile(
      {
        filePath,
        frame,
        typeServices: {
          session: 's1',
          binding: { generation: 1, sourceFileName: filePath } as never,
        },
        rules: { 'probe/capture': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      capturePlugins,
      coldServices,
    );
    expect(coldProbe.parseError).toBeUndefined();
    expect(coldProbe.ruleErrors).toBeUndefined();
    expect(programAccesses).toBe(0);
    const deferredScope = capturedSourceCode?.getScope(
      capturedSourceCode.ast,
    ) as { type?: string } | undefined;
    expect(deferredScope?.type).toBe('global');
    expect(programAccesses).toBe(0);
  });
});
