package default_rule_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/plugins/import/fixtures"
	default_rule "github.com/web-infra-dev/rslint/internal/plugins/import/rules/default"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/testutil/embedfs"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestDefaultModuleBoundaries(t *testing.T) {
	root := rule_tester.Root{
		Dir: tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/module-boundaries.txtar").Materialize(t, "")),
		FS:  osvfs.FS(),
	}
	for _, config := range []string{
		"tsconfig.json", "tsconfig.legacy.json", "tsconfig.force.json",
		"tsconfig.interop.json", "tsconfig.legacy-interop.json", "tsconfig.force-interop.json",
		"tsconfig.node.json", "tsconfig.node-interop.json",
	} {
		t.Run(config, func(t *testing.T) {
			fileName := "consumer.ts"
			if strings.Contains(config, "node") {
				fileName = "consumer.mts"
			}
			var valid []rule_tester.ValidTestCase
			for _, source := range []string{
				"common.cjs", "object.cjs", "properties.cjs", "common.js", "empty.cjs", "decoys.cjs",
				"meta.mjs", "default.mjs", "common-barrel.mjs", "named-common-barrel.mjs", "type-query.ts", "jsdoc.cjs",
				"import-only.cjs", "spaced-import.cjs", "comment-import.cjs", "comment-export.cjs",
				"non-js-space.cjs", "import-alias.cts", "reexport-import-only.mjs",
			} {
				valid = append(valid, rule_tester.ValidTestCase{
					Code: fmt.Sprintf("import value from './%s';", source), FileName: fileName,
				})
			}
			valid = append(valid,
				rule_tester.ValidTestCase{Code: `import type Value from './common.cjs';`, FileName: fileName},
				rule_tester.ValidTestCase{Code: `import value, { named } from './object.cjs';`, FileName: fileName},
				// RunRuleTester registers the rule under the name "test".
				rule_tester.ValidTestCase{Code: "// eslint-disable-next-line test\nimport value from './common-star.mjs';", FileName: fileName},
				rule_tester.ValidTestCase{Code: "/* eslint-disable test */\nimport value from './common-star.mjs';", FileName: fileName},
			)
			var invalid []rule_tester.InvalidTestCase
			// Only local namespace entries synthesize an interop default.
			interopDefaults := []string{"named.mjs", "mixed.cjs", "meta-named.mjs", "local-list.mjs", "namespace.mjs",
				"broken-default-local.mjs", "unicode-space.mjs", "unicode-line.mjs", "type-export.ts",
				"import-alias-export.cts", "empty-namespace.cts", "named.cts", "declared.d.cts", "remote-default.mjs"}
			for _, source := range []string{
				"named.mjs", "mixed.cjs", "import-binding.cjs", "meta-named.mjs",
				"common-star.mjs", "missing-barrel.mjs", "dynamic.cjs", "nested-dynamic.cjs", "computed-dynamic.cjs",
				"empty.mjs", "local-list.mjs", "remote-list.mjs", "namespace.mjs", "broken-default-local.mjs",
				"unicode-space.mjs", "unicode-line.mjs", "type-export.ts", "import-alias-export.cts",
				"empty-namespace.cts", "named.cts", "declared.d.cts", "remote-default.mjs", "comment-trigger.cjs",
			} {
				code := fmt.Sprintf("import value from './%s';", source)
				if strings.Contains(config, "interop") && slices.Contains(interopDefaults, source) {
					valid = append(valid, rule_tester.ValidTestCase{Code: code, FileName: fileName})
					continue
				}
				invalid = append(invalid, rule_tester.InvalidTestCase{
					Code: code, FileName: fileName,
					Errors: []rule_tester.InvalidTestCaseError{{
						MessageId: "noDefault", Message: fmt.Sprintf("No default export found in imported module %q.", "./"+source),
						Line: 1, Column: 8, EndLine: 1, EndColumn: 13,
					}},
				})
			}
			rule_tester.RunRuleTester(root, config, t, &default_rule.DefaultRule, valid, invalid)
		})
	}
}

// TestDefaultExtras locks in branches and edge shapes that the upstream test
// suite doesn't exercise. Each case carries an inline comment pointing at the
// specific branch / Dimension 4 row it covers, so future refactors can't
// silently regress them without breaking a named lock-in.
func TestDefaultExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&default_rule.DefaultRule,
		[]rule_tester.ValidTestCase{
			// A text loader exposes the file contents as a synthetic default.
			{Code: `import source from "./named-exports" with { type: "text" };`, TSConfig: "tsconfig.no-interop.json"},
			// Upstream synthesizes a default from local named exports with interop.
			{Code: `import value from "./named-exports";`},
			// ---- Dimension 4: declaration forms, side-effect import has no default specifier ----
			{Code: `import "./named-exports";`},
			// ---- Dimension 4: declaration forms, namespace import has no default specifier ----
			{Code: `import * as ns from "./named-exports";`},
			// ---- Dimension 4: declaration forms, named import has no default specifier ----
			{Code: `import { foo } from "./named-exports";`},
			// ---- Dimension 4: access/key forms N/A, import declarations have no receiver/key expression ----
			// ---- Dimension 4: receiver/expression wrappers N/A, default import specifiers cannot be parenthesized ----
			// ---- Dimension 4: nesting/traversal boundaries N/A, ES imports are module-level declarations ----
			// ---- Dimension 4: graceful degradation, unresolved module returns no export map ----
			{Code: `import missing from "./does-not-exist";`},
			// Locks in upstream checkDefault branch 1: defaultSpecifier is absent.
			{Code: `import { default as namedDefault } from "./named-exports";`},
			// Locks in upstream checkDefault branch 2: ExportMapBuilder.get returns null for non-ES modules.
			{Code: `import common from "./common";`},
			// Locks in upstream checkDefault branch 4: exports.get("default") is present.
			{Code: `import value from "./namespace-default";`},
			// ---- Real-user: #54 named export re-exported as default ----
			{Code: `import foo from "./named-default-export";`},
			// ---- Real-user: #545 default re-export from another module ----
			{Code: `import foo from "./default-export-from";`},
			// ---- Dimension 4: explicit unresolved default re-export is not reported ----
			{Code: `import foo from "./reexport-unresolved-as-default";`},
			// ---- Dimension 4: re-export cycle with a local default terminates as valid ----
			{Code: `import foo from "./cycle-with-local-default-a";`},
		},
		[]rule_tester.InvalidTestCase{
			// Request-specific views must not leak through the authored export cache.
			{
				Code:     "import source from './named-exports' with { type: 'text' };\nimport missing from './named-exports';",
				TSConfig: "tsconfig.no-interop.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noDefault", Message: noDefaultFromNamedExports, Line: 2, Column: 8, EndLine: 2, EndColumn: 15},
				},
			},
			{
				Code:     "import missing from './named-exports';\nimport source from './named-exports' with { type: 'text' };",
				TSConfig: "tsconfig.no-interop.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noDefault", Message: noDefaultFromNamedExports, Line: 1, Column: 8, EndLine: 1, EndColumn: 15},
				},
			},
			// ---- Dimension 4: declaration forms, default import plus named imports still checks the default specifier ----
			{
				Code:     `import missing, { foo } from "./named-exports";`,
				TSConfig: "tsconfig.no-interop.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noDefault", Message: noDefaultFromNamedExports, Line: 1, Column: 8, EndLine: 1, EndColumn: 15},
				},
			},
			// ---- Dimension 4: declaration forms, type-only default import still has a default specifier ----
			{
				Code:     `import type Missing from "./named-exports";`,
				TSConfig: "tsconfig.no-interop.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noDefault", Message: noDefaultFromNamedExports, Line: 1, Column: 13, EndLine: 1, EndColumn: 20},
				},
			},
			// ---- Dimension 4: diagnostic position on multiline import declaration ----
			{
				Code:     "import\n  baz\nfrom \"./named-exports\";",
				TSConfig: "tsconfig.no-interop.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noDefault", Message: noDefaultFromNamedExports, Line: 2, Column: 3, EndLine: 2, EndColumn: 6},
				},
			},
			// Locks in upstream checkDefault branch 3: exports.get("default") is undefined.
			{
				Code:     `import missing from "./named-exports";`,
				TSConfig: "tsconfig.no-interop.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noDefault", Message: noDefaultFromNamedExports, Line: 1, Column: 8, EndLine: 1, EndColumn: 15},
				},
			},
			// ---- Real-user: #328 star exports do not include default ----
			{
				Code: `import barDefault from "./re-export";`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noDefault", Message: `No default export found in imported module "./re-export".`, Line: 1, Column: 8, EndLine: 1, EndColumn: 18},
				},
			},
			// ---- Dimension 4: explicit default re-export checks the remote local name ----
			{
				Code: `import missing from "./reexport-missing-as-default";`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noDefault", Message: `No default export found in imported module "./reexport-missing-as-default".`, Line: 1, Column: 8, EndLine: 1, EndColumn: 15},
				},
			},
			// ---- Dimension 4: re-export cycle without a local default terminates as missing ----
			{
				Code: `import cycle from "./cycle-default-a";`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noDefault", Message: `No default export found in imported module "./cycle-default-a".`, Line: 1, Column: 8, EndLine: 1, EndColumn: 13},
				},
			},
		},
	)
}

func TestDefaultSyntheticImports(t *testing.T) {
	root := rule_tester.Root{
		Dir: tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/synthetic-defaults.txtar").Materialize(t, "")),
		FS:  bundled.WrapFS(osvfs.FS()),
	}
	for _, config := range []string{
		"tsconfig.json",
		"tsconfig.no-interop.json",
		"tsconfig.synthetic.json",
		"tsconfig.preserve.json",
		"tsconfig.nodenext.json",
		"tsconfig.node16.json",
	} {
		t.Run(config, func(t *testing.T) {
			rule_tester.RunRuleTester(root, config, t, &default_rule.DefaultRule,
				[]rule_tester.ValidTestCase{
					// Merged value declarations remain visible after a namespace.
					{Code: `import micromatch from "micromatch"; micromatch.matcher("*.ts"); micromatch.scan("*.ts");`},
					{Code: `import micromatch from "micromatch";`, FileName: "consumer.mts"},
					{Code: `import type Micromatch from "micromatch";`},
					{Code: `import match from "./merged-value-first";`},
					{Code: `import match from "./merged-function";`},
					{Code: `import match from "./micromatch-barrel";`},
					// #2369: React-style export assignments support type and value imports.
					{Code: `import type React from "react";`},
					{Code: `import React from "react";`},
					{Code: `import React, { createElement } from "react";`},
					{Code: `import React from "./barrel";`},
					{Code: `import value from "./declared";`},
					{Code: `import value from "./empty-namespace";`},
					{Code: `import value from "./namespace";`},
				},
				[]rule_tester.InvalidTestCase{
					// Synthetic defaults do not hide missing defaults in ES modules.
					{Code: `import value from "./named";`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noDefault"}}},
					{Code: `import type Value from "./named";`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noDefault"}}},
					{Code: `import value from "./named.mjs";`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noDefault"}}},
					{Code: `import value from "esm-only";`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noDefault"}}},
					{Code: `import value from "./marked";`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noDefault"}}},
					{Code: `import value from "./missing-default";`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noDefault"}}},
					{Code: `import value from "./declared-missing-default";`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noDefault"}}},
				})
		})
	}
	for _, config := range []string{
		"tsconfig.no-synthetic.json", "tsconfig.interop-no-synthetic.json",
		"tsconfig.nodenext-no-interop.json", "tsconfig.nodenext-no-synthetic.json",
	} {
		t.Run(config, func(t *testing.T) {
			valid := []rule_tester.ValidTestCase{
				{Code: `import value from "./actual-default";`},
				// A merged const/function supplies a default independently of namespace interop.
				{Code: `import micromatch from "micromatch";`},
				{Code: `import type Micromatch from "micromatch";`},
				{Code: `import match from "./merged-value-first";`},
				{Code: `import match from "./merged-function";`},
				{Code: `import match from "./micromatch-barrel";`},
			}
			if config == "tsconfig.interop-no-synthetic.json" {
				// Keep upstream's explicit interop behavior for ordinary ES modules.
				valid = append(valid,
					rule_tester.ValidTestCase{Code: `import value from "./named";`},
					rule_tester.ValidTestCase{Code: `import value from "./named.mjs";`},
					rule_tester.ValidTestCase{Code: `import value from "esm-only";`},
				)
			}
			rule_tester.RunRuleTester(root, config, t, &default_rule.DefaultRule,
				valid,
				[]rule_tester.InvalidTestCase{
					{Code: `import type React from "react";`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noDefault", Line: 1, Column: 13, EndLine: 1, EndColumn: 18}}},
					{Code: `import React from "react";`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noDefault", Line: 1, Column: 8, EndLine: 1, EndColumn: 13}}},
					{Code: `import React from "./barrel";`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noDefault"}}},
					{Code: `import value from "./declared";`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noDefault"}}},
					{Code: `import value from "./empty-namespace";`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noDefault"}}},
					{Code: `import value from "./namespace";`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noDefault"}}},
				})
		})
	}
}

func TestDefaultSkippedBabelReExportSyntaxIsNotParsedByTsgo(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		code string
	}{
		{name: "default re-export", code: `export bar from "./bar"`},
		{name: "default plus named re-export", code: `export bar, { foo } from "./bar"`},
		{name: "default plus namespace re-export", code: `export bar, * as names from "./bar"`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rootDir := fixtures.GetRootDir()
			fileName := "file.ts"
			fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{tspath.ResolvePath(rootDir.Dir, fileName): tc.code})
			host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
			_, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
			if err == nil {
				t.Fatalf("expected tsgo parse error for %q", tc.code)
			}
			var syntacticError *hostfs.SyntacticError
			if !errors.As(err, &syntacticError) {
				t.Fatalf("expected *utils.SyntacticError for %q, got %T: %v", tc.code, err, err)
			}
		})
	}
}

func TestDefaultSkippedFooES7ParseErrorIsParsedByTsgo(t *testing.T) {
	t.Parallel()

	rootDir := fixtures.GetRootDir()
	fileName := "foo-es7-consumer.ts"
	code := `import Foo from "./jsx/FooES7.js";`
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{tspath.ResolvePath(rootDir.Dir, fileName): code})
	host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
	if _, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.allow-js.json", host); err != nil {
		t.Fatalf("expected tsgo to parse upstream FooES7.js fixture, got %T: %v", err, err)
	}
}

func TestDefaultImportUtilsRegressions(t *testing.T) {
	const dir = "/default-import-utils-regressions"
	root := embedfs.Root{
		Dir: dir,
		FS: hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
			tspath.ResolvePath(dir, "tsconfig.json"):               `{"compilerOptions":{"allowJs":true,"noLib":true,"module":"commonjs","esModuleInterop":false,"allowSyntheticDefaultImports":false},"include":["**/*"]}`,
			tspath.ResolvePath(dir, "tsconfig.interop.json"):       `{"compilerOptions":{"allowJs":true,"noLib":true,"module":"commonjs","esModuleInterop":true},"include":["**/*"]}`,
			tspath.ResolvePath(dir, "tsconfig.node18.json"):        `{"compilerOptions":{"noLib":true,"module":"node18","moduleResolution":"node16"},"include":["**/*"]}`,
			tspath.ResolvePath(dir, "tsconfig.node20.json"):        `{"compilerOptions":{"noLib":true,"module":"node20","moduleResolution":"node16"},"include":["**/*"]}`,
			tspath.ResolvePath(dir, "ns.d.ts"):                     `declare namespace NS { export const Component: () => void; } export = NS;`,
			tspath.ResolvePath(dir, "ns-component-default.ts"):     `export { Component as default } from "./ns";`,
			tspath.ResolvePath(dir, "ns-dotted-inner.ts"):          `namespace NS { export const own = 1; namespace Foo.Bar { export const x = 1; } export namespace Simple { export const y = 1; } } export = NS;`,
			tspath.ResolvePath(dir, "facade-dotted-inner.ts"):      `export { Foo as default } from "./ns-dotted-inner";`,
			tspath.ResolvePath(dir, "facade-simple-inner.ts"):      `export { Simple as default } from "./ns-dotted-inner";`,
			tspath.ResolvePath(dir, "facade-own-inner.ts"):         `export { own as default } from "./ns-dotted-inner";`,
			tspath.ResolvePath(dir, "umd.d.ts"):                    `declare namespace Lib { const helper: () => void; } export as namespace Lib; export {};`,
			tspath.ResolvePath(dir, "umd-alias.ts"):                `export { helper as default } from "./umd";`,
			tspath.ResolvePath(dir, "empty.ts"):                    `export const other = 1;`,
			tspath.ResolvePath(dir, "has-foo.ts"):                  `export const foo = 1;`,
			tspath.ResolvePath(dir, "shadow-explicit-first.ts"):    `export { missing as foo } from "./empty"; export * from "./has-foo";`,
			tspath.ResolvePath(dir, "shadow-star-first.ts"):        `export * from "./has-foo"; export { missing as foo } from "./empty";`,
			tspath.ResolvePath(dir, "shadow-default-a.ts"):         `export { foo as default } from "./shadow-explicit-first";`,
			tspath.ResolvePath(dir, "shadow-default-b.ts"):         `export { foo as default } from "./shadow-star-first";`,
			tspath.ResolvePath(dir, "runtime-fn-ns.ts"):            `function foo() { return 1; } namespace foo { export const x = 2; } export = foo;`,
			tspath.ResolvePath(dir, "overload-fn-ns.ts"):           `namespace foo { export const x = 2; } function foo(x: string): void; function foo(x: any) {} export = foo;`,
			tspath.ResolvePath(dir, "named-only.js"):               `export const x = 1;`,
			tspath.ResolvePath(dir, "cjs-leaf.js"):                 `module.exports = { real: 1 };`,
			tspath.ResolvePath(dir, "barrel-excluded-star.ts"):     "export const own = 1;\nexport * from \"./named-only.js\";",
			tspath.ResolvePath(dir, "facade-excluded-star.ts"):     `export { typo as default } from "./barrel-excluded-star";`,
			tspath.ResolvePath(dir, "barrel-cjs-excluded-star.ts"): "export const own = 1;\nexport * from \"./cjs-leaf.js\";",
			tspath.ResolvePath(dir, "facade-cjs-excluded-star.ts"): `export { typo as default } from "./barrel-cjs-excluded-star";`,
			tspath.ResolvePath(dir, "index.ts"):                    `export {};`,
		}),
	}
	rule_tester.RunRuleTester(root, "tsconfig.json", t, &default_rule.DefaultRule,
		[]rule_tester.ValidTestCase{
			// Bug 1(a): export = Namespace member re-exported as default.
			{Code: `import Comp from "./ns-component-default";`},
			{Code: `import simple from "./facade-simple-inner";`},
			{Code: `import own from "./facade-own-inner";`},
			// Bug 2: bodyless overload function merged with namespace + export =.
			{Code: `import foo from "./overload-fn-ns";`},
			// Bug 2 + Bug 3: runtime function + namespace + export = is valid with inferred Node18/Node20 synthetic defaults.
			{Code: `import foo from "./runtime-fn-ns";`, TSConfig: "tsconfig.node18.json"},
			{Code: `import foo from "./runtime-fn-ns";`, TSConfig: "tsconfig.node20.json"},
			// Bug 3: Node18 and Node20 infer synthetic defaults for export = Namespace.
			{Code: `import NS from "./ns";`, TSConfig: "tsconfig.node18.json"},
			{Code: `import NS from "./ns";`, TSConfig: "tsconfig.node20.json"},
			// Explicit esModuleInterop exposes UMD export as namespace members.
			{Code: `import value from "./umd-alias";`, TSConfig: "tsconfig.interop.json"},
			// Bug 4: import/extensions excludes unconfigured extensions from direct default checks.
			{Code: `import x from "./named-only.js";`, Settings: map[string]any{"import/extensions": []any{".ts"}}},
		},
		[]rule_tester.InvalidTestCase{
			// Private dotted namespace inside export = NS does not expose its first segment.
			{
				Code: `import value from "./facade-dotted-inner";`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noDefault",
					Message:   `No default export found in imported module "./facade-dotted-inner".`,
					Line:      1, Column: 8, EndLine: 1, EndColumn: 13,
				}},
			},
			// Bug 1(b): missing explicit re-export shadows export * in either order.
			{
				Code: `import foo from "./shadow-default-a";`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noDefault",
					Message:   `No default export found in imported module "./shadow-default-a".`,
					Line:      1, Column: 8, EndLine: 1, EndColumn: 11,
				}},
			},
			{
				Code: `import foo from "./shadow-default-b";`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noDefault",
					Message:   `No default export found in imported module "./shadow-default-b".`,
					Line:      1, Column: 8, EndLine: 1, EndColumn: 11,
				}},
			},
			// Runtime function + namespace + export = still requires synthetic defaults / interop.
			{
				Code: `import x from "./runtime-fn-ns";`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noDefault",
					Message:   `No default export found in imported module "./runtime-fn-ns".`,
					Line:      1, Column: 8, EndLine: 1, EndColumn: 9,
				}},
			},
			// Inferred Node18/Node20 interop does not expose UMD export as namespace members.
			{
				Code:     `import value from "./umd-alias";`,
				TSConfig: "tsconfig.node18.json",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noDefault",
					Message:   `No default export found in imported module "./umd-alias".`,
					Line:      1, Column: 8, EndLine: 1, EndColumn: 13,
				}},
			},
			{
				Code:     `import value from "./umd-alias";`,
				TSConfig: "tsconfig.node20.json",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noDefault",
					Message:   `No default export found in imported module "./umd-alias".`,
					Line:      1, Column: 8, EndLine: 1, EndColumn: 13,
				}},
			},
			// Extension-excluded star export (ESM or CommonJS) inside a barrel does not hide missing names re-exported as default.
			{
				Code:     `import value from "./facade-excluded-star";`,
				Settings: map[string]any{"import/extensions": []any{".ts"}},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noDefault",
					Message:   `No default export found in imported module "./facade-excluded-star".`,
					Line:      1, Column: 8, EndLine: 1, EndColumn: 13,
				}},
			},
			{
				Code:     `import value from "./facade-cjs-excluded-star";`,
				Settings: map[string]any{"import/extensions": []any{".ts"}},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noDefault",
					Message:   `No default export found in imported module "./facade-cjs-excluded-star".`,
					Line:      1, Column: 8, EndLine: 1, EndColumn: 13,
				}},
			},
			// Bug 4: import/parsers re-enables checking for .js when import/extensions only lists .ts.
			{
				Code: `import x from "./named-only.js";`,
				Settings: map[string]any{
					"import/extensions": []any{".ts"},
					"import/parsers":    map[string]any{"custom": []any{".js"}},
				},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noDefault",
					Message:   `No default export found in imported module "./named-only.js".`,
					Line:      1, Column: 8, EndLine: 1, EndColumn: 9,
				}},
			},
		},
	)
}
