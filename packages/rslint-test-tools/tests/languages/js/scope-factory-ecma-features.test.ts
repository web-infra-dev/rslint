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

describe('scope-factory: JSX scope projection and compiler fallback', () => {
  function referenceCountFor(
    code: string,
    bindingName: string,
    options: {
      filePath?: string;
      compilerOptions?: {
        jsx?: number;
        jsxFactory?: string;
        jsxFragmentFactory?: string;
        jsxImportSource?: string;
        reactNamespace?: string;
      };
      useTsScope?: boolean;
      jsxPragma?: string | null;
      jsxFragmentName?: string | null;
    } = {},
  ): number {
    const filePath = options.filePath ?? 'view.tsx';
    const ast = projectSyntax(filePath, code, 'module').ast;
    const manager = makeScopeManagerFactory(ast, {
      filePath,
      sourceType: 'module',
      useTsScope: options.useTsScope,
      compilerOptions: options.compilerOptions,
      jsxPragma: options.jsxPragma,
      jsxFragmentName: options.jsxFragmentName,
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

  test('explicit jsxPragma / jsxFragmentName from Go take precedence over compilerOptions', () => {
    const reactCode =
      "import React from 'react';\nexport const el = <div />;\n";
    expect(
      referenceCountFor(reactCode, 'React', {
        compilerOptions: { jsx: 2 },
        jsxPragma: null,
        jsxFragmentName: null,
      }),
    ).toBe(0);

    const customCode =
      "import { h, Frag } from 'preact';\nexport const el = <><div /></>;\n";
    expect(
      referenceCountFor(customCode, 'h', {
        compilerOptions: { jsx: 4 },
        jsxPragma: 'h',
        jsxFragmentName: 'Frag',
      }),
    ).toBe(1);
    expect(
      referenceCountFor(customCode, 'Frag', {
        compilerOptions: { jsx: 4 },
        jsxPragma: 'h',
        jsxFragmentName: 'Frag',
      }),
    ).toBe(1);
  });

  test('standalone compilerOptions fallback handles automatic and classic JSX', () => {
    const reactCode =
      "import React from 'react';\nexport const el = <div />;\n";
    expect(
      referenceCountFor(reactCode, 'React', { compilerOptions: { jsx: 4 } }),
    ).toBe(0);
    expect(
      referenceCountFor(reactCode, 'React', { compilerOptions: { jsx: 5 } }),
    ).toBe(0);
    expect(
      referenceCountFor(reactCode, 'React', {
        compilerOptions: { jsx: 1, jsxImportSource: 'preact' },
      }),
    ).toBe(0);
    expect(
      referenceCountFor(reactCode, 'React', { compilerOptions: { jsx: 2 } }),
    ).toBe(1);
    expect(
      referenceCountFor(
        "import CustomNS from 'custom';\nexport const el = <div />;\n",
        'CustomNS',
        { compilerOptions: { jsx: 2, reactNamespace: 'CustomNS' } },
      ),
    ).toBe(1);
    expect(
      referenceCountFor(
        "import React from 'react';\nimport { h } from 'preact';\nexport const el = <></>;\n",
        'React',
        { compilerOptions: { jsx: 2, jsxFactory: 'h' } },
      ),
    ).toBe(1);
  });

  test('lintFile forwards Go-projected jsxScope and compiler fallback to ScopeManager', () => {
    const probeRefs = (
      code: string,
      bindingName: string,
      opts: {
        jsxScope?: {
          readonly pragma: string | null;
          readonly fragment: string | null;
        };
        compilerOptions?: {
          jsx?: number;
          jsxFactory?: string;
          jsxFragmentFactory?: string;
          jsxImportSource?: string;
          reactNamespace?: string;
        };
      },
    ): number => {
      let count = -1;
      const plugins: LoadedPlugins = {
        plugins: [],
        rules: new Map<string, unknown>([
          [
            'stub/jsx-refs',
            {
              meta: { name: 'jsx-refs' },
              create(ctx: RuleContext) {
                return {
                  Program() {
                    const sm = ctx.sourceCode.scopeManager as {
                      globalScope: {
                        childScopes: Array<{
                          set: Map<string, { references: unknown[] }>;
                        }>;
                      };
                    };
                    count =
                      sm.globalScope.childScopes[0]?.set.get(bindingName)
                        ?.references.length ?? -1;
                  },
                };
              },
            },
          ],
        ]),
      };
      const result = runLintFile(
        {
          filePath: 'view.tsx',
          frame: projectFrame('view.tsx', code, 'module'),
          jsxScope: opts.jsxScope,
          rules: { 'stub/jsx-refs': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
        },
        plugins,
        opts.compilerOptions
          ? () =>
              ({
                program: {
                  getCompilerOptions: () => opts.compilerOptions,
                },
              }) as unknown as ReturnType<
                NonNullable<Parameters<typeof runLintFile>[2]>
              >
          : undefined,
      );
      expect(result.ruleErrors).toBeUndefined();
      return count;
    };

    const reactCode =
      "import React from 'react';\nexport const el = <div />;\n";
    // Pre-resolved jsxScope from Go overrides compilerOptions without re-parsing pragmas.
    expect(
      probeRefs(reactCode, 'React', {
        jsxScope: { pragma: null, fragment: null },
        compilerOptions: { jsx: 2 },
      }),
    ).toBe(0);
    expect(
      probeRefs(
        "import { h, Frag } from 'preact';\nexport const el = <><div /></>;\n",
        'Frag',
        { jsxScope: { pragma: 'h', fragment: 'Frag' } },
      ),
    ).toBe(1);
    // Standalone lintFile without jsxScope falls back to compilerOptions.
    expect(probeRefs(reactCode, 'React', { compilerOptions: { jsx: 4 } })).toBe(
      0,
    );
    expect(
      probeRefs(reactCode, 'React', {
        compilerOptions: { jsx: 1, jsxImportSource: 'preact' },
      }),
    ).toBe(0);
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

  test('syntax-only parserServices with program: null keeps JS files on eslint-scope and TS files on TS scope', () => {
    const code =
      'export const identity = (value) => value;\nexport const Example = class {};\n';
    const jsAst = projectSyntax('probe.js', code, 'module').ast;
    const jsManager = makeScopeManagerFactory(jsAst, {
      filePath: 'probe.js',
      sourceType: 'module',
      parserServices: { program: null },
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
      parserServices: { program: null },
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
});
