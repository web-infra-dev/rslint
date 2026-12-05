import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import { describe, test, expect } from 'rstack/test';
import {
  defineConfig,
  globalIgnores,
  NATIVE_PLUGINS,
  NATIVE_PLUGIN_DECL_ALIASES,
  NATIVE_PLUGIN_RESERVED_NAMES,
} from '../src/config/define-config.js';
import type {
  ParserOptions,
  RuleEntry,
  RulesRecord,
} from '../src/config/define-config.js';

describe('globalIgnores', () => {
  test('returns a config entry containing only the ignores', () => {
    expect(globalIgnores(['dist/**', 'node_modules/**'])).toEqual({
      ignores: ['dist/**', 'node_modules/**'],
    });
  });

  test('produces an entry with no keys other than `ignores`', () => {
    // The global-ignore semantics rely on the entry having ONLY `ignores`
    // (no files/rules/plugins/settings/languageOptions). Lock that in so the
    // go-side `isGlobalIgnoreEntry` keeps recognizing it as a global ignore.
    expect(Object.keys(globalIgnores(['dist/**']))).toEqual(['ignores']);
  });

  test('returns the same patterns array reference', () => {
    const patterns = ['dist/**'];
    expect(globalIgnores(patterns).ignores).toBe(patterns);
  });

  test('throws TypeError when patterns is not an array', () => {
    // @ts-expect-error testing the runtime guard against non-array input
    expect(() => globalIgnores('dist/**')).toThrow(TypeError);
    // @ts-expect-error testing the runtime guard against non-array input
    expect(() => globalIgnores('dist/**')).toThrow(
      'ignorePatterns must be an array',
    );
  });

  test('throws TypeError when patterns is empty', () => {
    expect(() => globalIgnores([])).toThrow(TypeError);
    expect(() => globalIgnores([])).toThrow(
      'ignorePatterns must contain at least one pattern',
    );
  });
});

describe('RuleEntry / RulesRecord typing', () => {
  // Compile-time only — checked by `pnpm typecheck`, not by rstest's
  // (type-stripping) test runner. Locks in that `RuleEntry<Options>`
  // distributes a union-of-tuples `Options` over the severity + rest-args
  // shape, matching the `generate-rule-option-types` rslib plugin's output
  // (../generate-rule-option-types.ts).
  test('RuleEntry<Options> distributes options over severities', () => {
    type Options = [] | [{ allow?: string[] }];
    const bareSeverity: RuleEntry<Options> = 'error';
    const severityOnly: RuleEntry<Options> = ['warn'];
    const withOptions: RuleEntry<Options> = ['error', { allow: ['log'] }];
    // @ts-expect-error `nope` isn't a key of Options' option object
    const wrongShape: RuleEntry<Options> = ['error', { nope: true }];
    const tooManyArgs: RuleEntry<Options> = [
      'error',
      { allow: ['log'] },
      // @ts-expect-error Options has no third tuple slot
      'extra',
    ];

    expect(bareSeverity).toBe('error');
    expect(severityOnly).toEqual(['warn']);
    expect(withOptions).toEqual(['error', { allow: ['log'] }]);
    expect(wrongShape).toEqual(['error', { nope: true }]);
    expect(tooManyArgs).toEqual(['error', { allow: ['log'] }, 'extra']);
  });

  test('RulesRecord still accepts arbitrary community rule keys via its fallback index signature', () => {
    const rules: RulesRecord = {
      'some-community-plugin/some-rule': ['error', 1, 2, 3],
      'another-rule': 'warn',
    };
    expect(rules['some-community-plugin/some-rule']).toEqual([
      'error',
      1,
      2,
      3,
    ]);
  });
});

describe('defineConfig languageOptions typing', () => {
  test('accepts supported project modes and explicit resets', () => {
    const parserOptions: ParserOptions[] = [
      { projectService: true, tsconfigRootDir: '/workspace' },
      { projectService: false, project: './tsconfig.app.json' },
      { projectService: false, project: [] },
      { project: false },
      { project: null },
    ];
    const config = defineConfig(
      parserOptions.map((options) => ({
        languageOptions: { parserOptions: options },
      })),
    );
    expect(
      config.flat().map((entry) => entry.languageOptions?.parserOptions),
    ).toEqual(parserOptions);

    defineConfig([
      {
        languageOptions: {
          // @ts-expect-error null service is only a runtime compatibility value
          parserOptions: { projectService: null },
        },
      },
      {
        languageOptions: {
          // @ts-expect-error null root is only a runtime compatibility value
          parserOptions: { tsconfigRootDir: null },
        },
      },
      {
        languageOptions: {
          // @ts-expect-error only boolean projectService is supported
          parserOptions: { projectService: { allowDefaultProject: ['*.js'] } },
        },
      },
      {
        languageOptions: {
          // @ts-expect-error legacy project:true is unsupported
          parserOptions: { project: true },
        },
      },
    ]);
  });

  test('accepts every supported sourceType', () => {
    const config = defineConfig([
      { languageOptions: { sourceType: 'module' } },
      { languageOptions: { sourceType: 'script' } },
      { languageOptions: { sourceType: 'commonjs' } },
    ]);

    // Compile-time assertion: defineConfig's public declaration rejects values
    // outside the runtime-supported sourceType set.
    defineConfig([
      {
        // @ts-expect-error `esm` is not a supported sourceType
        languageOptions: { sourceType: 'esm' },
      },
    ]);

    expect(config).toEqual([
      { languageOptions: { sourceType: 'module' } },
      { languageOptions: { sourceType: 'script' } },
      { languageOptions: { sourceType: 'commonjs' } },
    ]);
  });
});

describe('NATIVE_PLUGIN_RESERVED_NAMES cross-language sync', () => {
  test('matches bundledPluginDeclarations in internal/config/plugin_declarations.go', () => {
    const goFile = fileURLToPath(
      new URL(
        '../../../internal/config/plugin_declarations.go',
        import.meta.url,
      ),
    );
    const source = fs
      .readFileSync(goFile, 'utf8')
      .replace(/\/\*[\s\S]*?\*\//g, '')
      .replace(/\/\/[^\n]*/g, '');
    const blockMatch =
      /var bundledPluginDeclarations = \[\]bundledPluginDeclaration\{([\s\S]*?)\n\}/.exec(
        source,
      );
    if (!blockMatch) {
      throw new Error(
        'bundledPluginDeclarations not found in plugin_declarations.go',
      );
    }

    const expectedNamespaces = new Set<string>();
    const expectedAliases = new Set<string>();
    const entryRe =
      /\{\s*ruleNamespace:\s*"([^"]+)"\s*,\s*declarationNames:\s*\[\]string\{([^}]+)\}\s*,?\s*\}/g;
    let remainder = blockMatch[1];
    for (const match of blockMatch[1].matchAll(entryRe)) {
      const namespace = match[1];
      expectedNamespaces.add(namespace);
      const rawNames = match[2];
      let namesRemainder = rawNames;
      for (const nameMatch of rawNames.matchAll(/"([^"]+)"/g)) {
        if (nameMatch[1] !== namespace) {
          expectedAliases.add(nameMatch[1]);
        }
        namesRemainder = namesRemainder.replace(nameMatch[0], '');
      }
      // Reject unparsed tokens inside declarationNames (e.g. raw strings or constants).
      expect(namesRemainder.replace(/[\s,]/g, '')).toBe('');
      remainder = remainder.replace(match[0], '');
    }

    // Reject unparsed struct entries (e.g. reordered fields or newly added fields)
    // so the sync test cannot silently skip a Go entry.
    expect(remainder.replace(/[\s,]/g, '')).toBe('');
    expect(expectedNamespaces.size).toBeGreaterThan(0);
    expect([...NATIVE_PLUGINS].sort()).toEqual([...expectedNamespaces].sort());
    expect([...NATIVE_PLUGIN_DECL_ALIASES].sort()).toEqual(
      [...expectedAliases].sort(),
    );
    expect([...NATIVE_PLUGIN_RESERVED_NAMES].sort()).toEqual(
      [...new Set([...expectedNamespaces, ...expectedAliases])].sort(),
    );
  });
});
