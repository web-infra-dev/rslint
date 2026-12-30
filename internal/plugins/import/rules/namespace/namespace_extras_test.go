package namespace_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/plugins/import/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/import/rules/namespace"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/testutil/embedfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// TestNamespaceExtras locks in branches and edge shapes that the upstream test
// suite doesn't exercise. Each case carries an inline comment pointing at the
// specific branch / Dimension 4 row / tsgo AST quirk it covers, so future
// refactors can't silently regress them without breaking a named lock-in.
func TestNamespaceExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&namespace.NamespaceRule,
		[]rule_tester.ValidTestCase{
			// ---- Dimension 4: receiver wrappers, multi-level parenthesized exported member remains valid ----
			{Code: `import * as names from "./named-exports"; console.log(((names)).a);`},
			// ---- Dimension 4: receiver wrappers, TS non-null expression is not an Identifier receiver ----
			{Code: `import * as names from "./named-exports"; console.log(names!.c);`},
			// ---- Dimension 4: receiver wrappers, TS as-expression is not an Identifier receiver ----
			{Code: `import * as names from "./named-exports"; console.log((names as any).c);`},
			// ---- Dimension 4: receiver wrappers, TS satisfies-expression is not an Identifier receiver ----
			{Code: `import * as names from "./named-exports"; console.log((names satisfies typeof names).c);`},
			// ---- Dimension 4: receiver wrappers, export-all namespace aliases are not recursively checked ----
			{Code: `import * as names from "./named-exports"; console.log(((names.deep)).e);`},
			// ---- Dimension 4: access/key forms, computed access is allowed when configured ----
			{Code: `import * as names from "./named-exports"; console.log(names[key]);`, Options: map[string]interface{}{"allowComputed": true}},
			// ---- Dimension 4: access/key forms, computed access after an export-all namespace alias is not checked ----
			{Code: `import * as names from "./named-exports"; console.log(names.deep["e"]);`},
			{Code: `import * as names from "./named-exports"; console.log(names.deep[key]);`, Options: map[string]interface{}{"allowComputed": true}},
			// ---- Dimension 4: access/key forms, private identifiers are N/A outside classes and cannot be namespace member syntax ----
			// ---- Dimension 4: declaration/container forms, default import points at an export-all namespace alias ----
			{Code: `import b from "./deep-namespace-chain/default"; console.log(b.c.d.e);`},
			// ---- Dimension 4: declaration/container forms, unresolved star exports keep the namespace open-ended ----
			{Code: `import * as unknown from "./unresolved-star-export"; console.log(unknown.anything.deep);`},
			// ---- Dimension 4: declaration/container forms, TS namespace declarations are not recursively checked ----
			{Code: `import * as ts from "./typescript-ambient-namespace"; ts.ambient.implicit(); ts.ambient.explicit();`},
			{Code: `import * as ts from "./typescript-ambient-namespace"; ts.ambient.missing();`},
			// ---- Dimension 4: declaration/container forms, string-named export-all default is not recursively checked ----
			{Code: `import names from "./default-export-namespace-string"; console.log(names.baz);`},
			// ---- Dimension 4: declaration/container forms, string-named export-all default is not recursively checked ----
			{Code: `import { "default" as names } from "./default-export-namespace-string"; console.log(names.baz);`},
			// ---- Real-user: default export that forwards a namespace import is validated, but ordinary parameter shadowing still wins ----
			{Code: `import binding from "./default-from-namespace-import"; function f(binding) { return binding.c; }`},
			// ---- Upstream parity: default import chains do not preserve namespace metadata for another default export ----
			{Code: `import binding from "./default-chain-from-namespace-import"; console.log(binding.c);`},
			// ---- Upstream parity: local named-import chains do not preserve namespace metadata for another local export ----
			{Code: `import { forwardedLocal } from "./namespace-import-local-reexport-chain"; console.log(forwardedLocal.c);`},
			// ---- Dimension 4: nesting/traversal boundaries, shadowed namespace in nested arrow is ignored ----
			{Code: `import * as names from "./named-exports"; const fn = (names) => names.c;`},
			// ---- Dimension 4: nesting/traversal boundaries, block-scoped shadowing is ignored ----
			{Code: `import * as names from "./named-exports"; { let names = {}; names.c; }`},
			// ---- Dimension 4: nesting/traversal boundaries, catch binding shadowing is ignored ----
			{Code: `import * as names from "./named-exports"; try { throw 1 } catch (names) { names.c; }`},
			// ---- Dimension 4: nesting/traversal boundaries, class declaration shadowing is ignored ----
			{Code: `import * as names from "./named-exports"; class names { method() { return names.c; } }`},
			// ---- Dimension 4: nesting/traversal boundaries, for-loop binding shadowing is ignored ----
			{Code: `import * as names from "./named-exports"; for (let names of []) { names.c; }`},
			// ---- Dimension 4: nesting/traversal boundaries, switch CaseBlock shadowing is ignored ----
			{Code: `import * as names from "./named-exports"; switch (x) { case 1: const names = { missing: 1 }; console.log(names.missing); break; }`},
			{Code: `import * as names from "./named-exports"; switch (x) { case 1: console.log(names.missing); break; case 2: let names = { missing: 1 }; break; }`},
			{Code: `import * as names from "./named-exports"; switch (x) { case 1: const names = { missing: 1 }; const { missing } = names; break; }`},
			// ---- Dimension 4: nesting/traversal boundaries, TS namespace ModuleBlock shadowing is ignored ----
			{Code: `import * as names from "./named-exports"; namespace Scope { const names = { missing: 1 }; console.log(names.missing); }`},
			{Code: `import * as names from "./named-exports"; namespace Scope { export const names = { missing: 1 }; console.log(names.missing); }`},
			{Code: `import * as names from "./named-exports"; namespace Scope { if (cond) { var names = { missing: 1 }; } console.log(names.missing); }`},
			// ---- Dimension 4: nesting/traversal boundaries, class static block hoisted var shadowing is ignored ----
			{Code: `import * as names from "./named-exports"; class C { static { if (cond) { var names = { missing: 1 }; } console.log(names.missing); } }`},
			// ---- Dimension 4: graceful degradation, rest binding is skipped without masking sibling checks ----
			{Code: `import * as names from "./named-exports"; const { a, ...rest } = names;`},
			// ---- Dimension 4: graceful degradation, array binding pattern is ignored ----
			{Code: `import * as names from "./named-exports"; const [a] = names;`},
			// ---- Dimension 4: graceful degradation, empty object binding pattern is ignored ----
			{Code: `import * as names from "./named-exports"; const {} = names;`},
			// ---- Dimension 4: assignment forms, update expressions are not AssignmentExpression in upstream ----
			{Code: `import * as foo from './bar'; foo.foo++;`},
			// ---- Dimension 4: assignment forms, deep member assignments are validated but not reported as namespace assignment ----
			{Code: `import * as foo from './bar'; foo.foo.bar = 'y';`},

			// Locks in upstream processBodyStatement branch 1: non-import declarations do not populate namespaces.
			{Code: `const names = {}; console.log(names.c);`},
			// Locks in upstream processBodyStatement branch 2: side-effect imports have no specifiers.
			{Code: `import "./named-exports"; console.log(names.c);`},
			// Locks in upstream MemberExpression branch 1: non-Identifier receiver is ignored.
			{Code: `import * as names from "./named-exports"; console.log(getNames().c);`},
			// Locks in upstream VariableDeclarator branch 1: missing initializer is ignored.
			{Code: `import * as names from "./named-exports"; let value;`},
			// Locks in upstream VariableDeclarator branch 2: non-Identifier initializer is ignored.
			{Code: `import * as names from "./named-exports"; const { c } = getNames();`},
			// Locks in upstream testKey branch: non-object binding pattern is ignored.
			{Code: `import * as names from "./named-exports"; const value = names;`},

			// ---- Real-user: multiple export namespace re-exports resolve without false positives ----
			{Code: `import * as reexports from './namespace-reexports'; console.log(reexports.abc.B); console.log(reexports.def.F);`, FileName: "multiple-namespace-reexports/consumer.ts"},
			// ---- Upstream parity: export-all namespace alias missing members are not recursively checked ----
			{Code: `import * as reexports from './namespace-reexports'; console.log(reexports.abc.Missing);`, FileName: "multiple-namespace-reexports/consumer.ts"},
			// ---- Real-user: #456 allowComputed permits dynamic namespace access ----
			{Code: `import * as Module from './named-exports'; function getItem(name) { return Module[name]; }`, Options: map[string]interface{}{"allowComputed": true}},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `import * as names from "./named-exports" with { type: "text" }; console.log(names.a);`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notFound", Message: `'a' not found in imported namespace 'names'.`,
				}},
			},
			// ---- Dimension 4: receiver wrappers, parenthesized receiver still reports missing member ----
			{
				Code: `import * as names from "./named-exports"; console.log(((names)).c);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notFound", Message: notFoundNamesC, Line: 1, Column: 65, EndLine: 1, EndColumn: 66},
				},
			},
			// ---- Dimension 4: access/key forms, string element access is reported as computed rather than validated ----
			{
				Code: `import * as names from "./named-exports"; console.log(names["a"]);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "computed", Message: computedNames, Line: 1, Column: 61, EndLine: 1, EndColumn: 64},
				},
			},
			// ---- Dimension 4: access/key forms, numeric element access is reported as computed ----
			{
				Code: `import * as names from "./named-exports"; console.log(names[0]);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "computed", Message: computedNames, Line: 1, Column: 61, EndLine: 1, EndColumn: 62},
				},
			},
			// ---- Dimension 4: options, empty options array keeps computed reporting enabled ----
			{
				Code:    `import * as names from "./named-exports"; console.log(names["a"]);`,
				Options: []interface{}{},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "computed", Message: computedNames, Line: 1, Column: 61, EndLine: 1, EndColumn: 64},
				},
			},
			// ---- Dimension 4: access/key forms, non-Identifier destructuring key is rejected ----
			{
				Code: `import * as names from "./named-exports"; const { "a": a } = names`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "onlyTopLevel", Message: "Only destructure top-level names.", Line: 1, Column: 51, EndLine: 1, EndColumn: 57},
				},
			},
			// ---- Dimension 4: access/key forms, computed destructuring key is rejected ----
			{
				Code: `import * as names from "./named-exports"; const { [a]: value } = names`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "onlyTopLevel", Message: "Only destructure top-level names.", Line: 1, Column: 51, EndLine: 1, EndColumn: 61},
				},
			},
			// ---- Dimension 4: declaration/container forms, namespace import from an empty ES module reports at import ----
			{
				Code: `import * as empty from "./empty-module";`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noExports", Message: `No exported names found in module './empty-module'.`, Line: 1, Column: 13, EndLine: 1, EndColumn: 18},
				},
			},
			// ---- Dimension 4: declaration/container forms, export namespace from an empty ES module reports at export ----
			{
				Code: `export * as empty from "./empty-module";`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noExports", Message: `No exported names found in module './empty-module'.`, Line: 1, Column: 8, EndLine: 1, EndColumn: 18},
				},
			},
			// ---- Dimension 4: nesting/traversal boundaries, outer namespace remains checked after inner shadowing scope ----
			{
				Code: `import * as names from "./named-exports"; function f(names) { return names.c } console.log(names.c);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notFound", Message: notFoundNamesC, Line: 1, Column: 98, EndLine: 1, EndColumn: 99},
				},
			},
			// ---- Dimension 4: graceful degradation, rest binding is skipped but missing sibling is still reported ----
			{
				Code: `import * as names from "./named-exports"; const { a, c, ...rest } = names;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notFound", Message: notFoundNamesC, Line: 1, Column: 54, EndLine: 1, EndColumn: 55},
				},
			},
			// Locks in upstream MemberExpression branch 5: missing direct member reports and stops.
			{
				Code: `import * as names from "./named-exports"; console.log(names.c.d);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notFound", Message: notFoundNamesC, Line: 1, Column: 61, EndLine: 1, EndColumn: 62},
				},
			},
			// Locks in upstream AssignmentExpression branch for compound assignment operators.
			{
				Code: `import * as foo from './bar'; foo.foo += 'y';`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "assignment", Message: `Assignment to member of namespace 'foo'.`, Line: 1, Column: 31, EndLine: 1, EndColumn: 45},
				},
			},
			// Locks in upstream ExportNamespaceSpecifier branch: empty export namespace reports without adding a local namespace.
			{
				Code: `export * as empty from "./empty-module"; console.log(empty.missing);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noExports", Message: `No exported names found in module './empty-module'.`, Line: 1, Column: 8, EndLine: 1, EndColumn: 18},
				},
			},
			// ---- Real-user: default export that forwards a namespace import exposes the namespace to default import consumers ----
			{
				Code: `import binding from "./default-from-namespace-import"; console.log(binding.c);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notFound", Message: `'c' not found in imported namespace 'binding'.`, Line: 1, Column: 76, EndLine: 1, EndColumn: 77},
				},
			},
			// ---- Real-user: declaration files that default-export a namespace import expose that namespace ----
			{
				Code: `import binding from "./default-from-namespace-import-declaration"; console.log(binding.c);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notFound", Message: `'c' not found in imported namespace 'binding'.`, Line: 1, Column: 88, EndLine: 1, EndColumn: 89},
				},
			},
			// ---- Upstream parity: local export of a namespace import preserves namespace metadata ----
			{
				Code: `import { forwarded } from "./namespace-import-local-reexport"; console.log(forwarded.c);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notFound", Message: `'c' not found in imported namespace 'forwarded'.`, Line: 1, Column: 86, EndLine: 1, EndColumn: 87},
				},
			},
			// ---- Upstream parity: namespace import of a local namespace re-export checks deeply ----
			{
				Code: `import * as wrapper from "./namespace-import-local-reexport"; console.log(wrapper.forwarded.c);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notFound", Message: `'c' not found in deeply imported namespace 'wrapper.forwarded'.`, Line: 1, Column: 93, EndLine: 1, EndColumn: 94},
				},
			},
			// ---- Upstream parity: source re-export preserves remote namespace metadata ----
			{
				Code: `import { forwardedAgain } from "./namespace-import-source-reexport"; console.log(forwardedAgain.c);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notFound", Message: `'c' not found in imported namespace 'forwardedAgain'.`, Line: 1, Column: 97, EndLine: 1, EndColumn: 98},
				},
			},
			// ---- Real-user: mirrors eslint-plugin-import when a same-name parameter's type annotation references the namespace ----
			{
				Code: `import binding from "./default-from-namespace-import"; class EntryData { private constructor(binding: binding.a) { this.value = binding.c; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notFound", Message: `'c' not found in imported namespace 'binding'.`, Line: 1, Column: 137, EndLine: 1, EndColumn: 138},
				},
			},
			// ---- Real-user: #456 default computed namespace access reports when allowComputed is false ----
			{
				Code: `import * as Module from './named-exports'; function getItem(name) { return Module[name]; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "computed", Message: `Unable to validate computed reference to imported namespace 'Module'.`, Line: 1, Column: 83, EndLine: 1, EndColumn: 87},
				},
			},
			// ---- Switch discriminant is outside CaseBlock scope and still validates the imported namespace ----
			{
				Code: `import * as names from "./named-exports"; switch (names.c) { case 1: const names = { c: 1 }; break; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notFound", Message: notFoundNamesC, Line: 1, Column: 57, EndLine: 1, EndColumn: 58},
				},
			},
			// ---- TS namespace without a shadowing declaration still validates the imported namespace ----
			{
				Code: `import * as names from "./named-exports"; namespace Scope { console.log(names.c); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notFound", Message: notFoundNamesC, Line: 1, Column: 79, EndLine: 1, EndColumn: 80},
				},
			},
		},
	)
}

func TestNamespaceHeritage(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &namespace.NamespaceRule, []rule_tester.ValidTestCase{
		{Code: `import * as names from './named-exports'; interface I extends names.a {}`},
		{Code: `import * as names from './named-exports'; class C implements names.a {}`},
		{Code: `import * as names from './named-exports'; type T = names.c;`},
		{Code: `import * as names from './named-exports'; type T = typeof names.c;`},
		{Code: `import * as names from './named-exports'; interface I extends Base<names.c> {}`},
		{Code: `import * as names from './named-exports'; function f(names) { class C implements names.c {} return C; }`},
	}, []rule_tester.InvalidTestCase{
		{
			Code:   `import * as names from './named-exports'; interface I extends names.c {}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "notFound", Message: notFoundNamesC, Line: 1, Column: 69, EndLine: 1, EndColumn: 70}},
		},
		{
			Code:   `import * as names from './named-exports'; class C implements names.c {}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "notFound", Message: notFoundNamesC, Line: 1, Column: 68, EndLine: 1, EndColumn: 69}},
		},
		{
			Code:   `import * as names from './named-exports'; class C extends names.c {}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "notFound", Message: notFoundNamesC, Line: 1, Column: 65, EndLine: 1, EndColumn: 66}},
		},
		{
			Code:   `import * as names from './named-exports'; interface I extends names.c.d {}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "notFound", Message: notFoundNamesC, Line: 1, Column: 69, EndLine: 1, EndColumn: 70}},
		},
	})
}

func TestNamespaceIgnoresContentMapperFailureStubs(t *testing.T) {
	const dir = "/namespace-content-mapper-stub"
	root := embedfs.Root{
		Dir: dir,
		FS: hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
			tspath.ResolvePath(dir, "node_modules/mapper/package.json"): `{"name":"mapper","typescript":{"contentMapper":{"exec":["mapper"]}}}`,
			tspath.ResolvePath(dir, "tsconfig.json"):                    `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler","moduleDetection":"force"},"contentMappers":[{"package":"mapper","extensions":[".toml"]}],"include":["index.ts","barrel.ts"]}`,
			tspath.ResolvePath(dir, "settings.toml"):                    "title = 'hello'\n",
			tspath.ResolvePath(dir, "barrel.ts"):                        "export * from './settings.toml';\n",
			tspath.ResolvePath(dir, "index.ts"):                         "export {};\n",
		}),
	}
	rule_tester.RunRuleTester(root, "tsconfig.json", t, &namespace.NamespaceRule, []rule_tester.ValidTestCase{
		{FileName: "index.ts", Code: `import * as s from './settings.toml'; console.log(s.title);`},
		{FileName: "index.ts", Code: `export * as s from './settings.toml';`},
		{FileName: "index.ts", Code: `import * as b from './barrel'; console.log(b.title);`},
	}, nil)
}

func TestNamespaceImportExtensionsAndStarShadowing(t *testing.T) {
	const dir = "/namespace-extensions-and-star-shadowing"
	root := embedfs.Root{
		Dir: dir,
		FS: hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
			tspath.ResolvePath(dir, "tsconfig.json"):               `{"compilerOptions":{"allowJs":true,"noLib":true,"module":"esnext","moduleResolution":"bundler"},"include":["**/*"]}`,
			tspath.ResolvePath(dir, "leaf-a.ts"):                   `export const onlyA = 1;`,
			tspath.ResolvePath(dir, "leaf-b.ts"):                   `export const onlyB = 1;`,
			tspath.ResolvePath(dir, "dep.ts"):                      `import * as nsA from "./leaf-a"; export { nsA as sub };`,
			tspath.ResolvePath(dir, "barrel-value.ts"):             `export const sub = { anything: 1 }; export * from "./dep";`,
			tspath.ResolvePath(dir, "barrel-ns.ts"):                `import * as nsB from "./leaf-b"; export { nsB as sub }; export * from "./dep";`,
			tspath.ResolvePath(dir, "barrel-excluded-star.ts"):     "export const own = 1;\nexport * from \"./leaf.js\";",
			tspath.ResolvePath(dir, "barrel-cjs-excluded-star.ts"): "export const own = 1;\nexport * from \"./cjs-leaf.js\";",
			tspath.ResolvePath(dir, "cjs-leaf.js"):                 `module.exports = { real: 1 };`,
			tspath.ResolvePath(dir, "legacy.cjs"):                  `exports.real = 1;`,
			tspath.ResolvePath(dir, "barrel-legacy-cjs.mjs"):       "export const own = 1;\nexport * from \"./legacy.cjs\";",
			tspath.ResolvePath(dir, "loader.mjs"):                  `void import("./leaf-a");`,
			tspath.ResolvePath(dir, "empty.js"):                    `export {};`,
			tspath.ResolvePath(dir, "leaf.js"):                     `export const present = 1;`,
			tspath.ResolvePath(dir, "ns-dotted-only.ts"):           `namespace NS { export namespace Foo.Bar { export const x = 1; } } export = NS;`,
			tspath.ResolvePath(dir, "ns-dotted-only-decl.d.ts"):    `declare namespace NS { export namespace Foo.Bar { const x: number; } } export = NS;`,
			tspath.ResolvePath(dir, "barrel-dotted-only.ts"):       `export * from "./ns-dotted-only";`,
			tspath.ResolvePath(dir, "index.ts"):                    `export {};`,
		}),
	}
	rule_tester.RunRuleTester(root, "tsconfig.json", t, &namespace.NamespaceRule,
		[]rule_tester.ValidTestCase{
			// Bug 4: import/extensions skips disallowed extensions.
			{FileName: "index.ts", Code: `import * as empty from "./empty.js";`, Settings: map[string]any{"import/extensions": []any{".ts"}}},
			{FileName: "index.ts", Code: `import * as leaf from "./leaf.js"; console.log(leaf.missing);`, Settings: map[string]any{"import/extensions": []any{".ts"}}},
			{FileName: "index.ts", Code: `import * as ns from "./barrel-excluded-star"; console.log(ns.own);`, Settings: map[string]any{"import/extensions": []any{".ts"}}},
			{FileName: "index.ts", Code: `import * as ns from "./barrel-cjs-excluded-star"; console.log(ns.own);`, Settings: map[string]any{"import/extensions": []any{".ts"}}},
			{FileName: "index.ts", Code: `import * as api from "./barrel-legacy-cjs.mjs"; console.log(api.own);`, Settings: map[string]any{"import/extensions": []any{".ts", ".js", ".cjs", ".mjs"}}},
			// Bug 5: local value export before export * is not overwritten with star namespace metadata.
			{FileName: "index.ts", Code: `import { sub } from "./barrel-value"; console.log(sub.anything);`},
			// Bug 5: local namespace export before export * keeps its own namespace metadata.
			{FileName: "index.ts", Code: `import { sub } from "./barrel-ns"; console.log(sub.onlyB);`},
			// Module whose export = NS contains only a dotted inner namespace is non-empty.
			{FileName: "index.ts", Code: `import * as api from "./ns-dotted-only";`},
			{FileName: "index.ts", Code: `export * as api from "./ns-dotted-only";`},
			{FileName: "index.ts", Code: `import * as api from "./ns-dotted-only-decl";`},
			{FileName: "index.ts", Code: `import * as api from "./barrel-dotted-only";`},
		},
		[]rule_tester.InvalidTestCase{
			// Excluded star export (ESM or CommonJS) inside a barrel must not hide missing names on that barrel.
			{
				FileName: "index.ts",
				Code:     `import * as ns from "./barrel-excluded-star"; console.log(ns.typo);`,
				Settings: map[string]any{"import/extensions": []any{".ts"}},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notFound",
					Message:   `'typo' not found in imported namespace 'ns'.`,
					Line:      1, Column: 62, EndLine: 1, EndColumn: 66,
				}},
			},
			{
				FileName: "index.ts",
				Code:     `import * as ns from "./barrel-cjs-excluded-star"; console.log(ns.typo);`,
				Settings: map[string]any{"import/extensions": []any{".ts"}},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notFound",
					Message:   `'typo' not found in imported namespace 'ns'.`,
					Line:      1, Column: 66, EndLine: 1, EndColumn: 70,
				}},
			},
			// Bug 4: import/parsers re-enables namespace validation for .js.
			{
				FileName: "index.ts",
				Code:     `import * as leaf from "./leaf.js"; console.log(leaf.missing);`,
				Settings: map[string]any{
					"import/extensions": []any{".ts"},
					"import/parsers":    map[string]any{"custom": []any{".js"}},
				},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notFound",
					Message:   `'missing' not found in imported namespace 'leaf'.`,
					Line:      1, Column: 53, EndLine: 1, EndColumn: 60,
				}},
			},
			// Bug 5: local namespace export before export * reports members absent from the local namespace.
			{
				FileName: "index.ts",
				Code:     `import { sub } from "./barrel-ns"; console.log(sub.onlyA);`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notFound",
					Message:   `'onlyA' not found in imported namespace 'sub'.`,
					Line:      1, Column: 52, EndLine: 1, EndColumn: 57,
				}},
			},
			// Dotted inner namespace keeps named member lookups precise.
			{
				FileName: "index.ts",
				Code:     `import * as api from "./ns-dotted-only"; console.log(api.Foo);`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notFound",
					Message:   `'Foo' not found in imported namespace 'api'.`,
					Line:      1, Column: 58, EndLine: 1, EndColumn: 61,
				}},
			},
			{
				FileName: "index.ts",
				Code:     `import * as api from "./ns-dotted-only"; console.log(api.missing);`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notFound",
					Message:   `'missing' not found in imported namespace 'api'.`,
					Line:      1, Column: 58, EndLine: 1, EndColumn: 65,
				}},
			},
			{
				FileName: "index.ts",
				Code:     `import * as api from "./ns-dotted-only-decl"; console.log(api.Foo);`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notFound",
					Message:   `'Foo' not found in imported namespace 'api'.`,
					Line:      1, Column: 63, EndLine: 1, EndColumn: 66,
				}},
			},
			// CommonJS star re-export must not hide typos in the barrel namespace.
			{
				FileName: "index.ts",
				Code:     `import * as api from "./barrel-legacy-cjs.mjs"; api.typo;`,
				Settings: map[string]any{"import/extensions": []any{".ts", ".js", ".cjs", ".mjs"}},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "notFound",
					Message:   `'typo' not found in imported namespace 'api'.`,
					Line:      1, Column: 53, EndLine: 1, EndColumn: 57,
				}},
			},
			// Module containing only dynamic import() builds an empty ExportMap.
			{
				FileName: "index.ts",
				Code:     `import * as loader from "./loader.mjs";`,
				Settings: map[string]any{"import/extensions": []any{".ts", ".js", ".cjs", ".mjs"}},
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "noExports",
					Message:   `No exported names found in module './loader.mjs'.`,
					Line:      1, Column: 13, EndLine: 1, EndColumn: 19,
				}},
			},
		},
	)
}

func TestNamespaceSkipsExpressionListenersWithoutNamespaces(t *testing.T) {
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/no-namespaces.ts",
		PathKey:  "/no-namespaces.ts",
	}, `const obj = { a: 1 }; console.log(obj.a); export * as ns from "./empty-module";`, core.ScriptKindTS)

	listeners := namespace.NamespaceRule.Run(rule.RuleContext{SourceFile: sf}, nil)
	if len(listeners) != 1 || listeners[ast.KindNamespaceExport] == nil {
		t.Fatalf("expected only KindNamespaceExport listener when no namespaces are imported, got %d listeners", len(listeners))
	}
}

func TestNamespaceResolvesOncePerImportDeclarationAndSkipsCachedNonNamespaces(t *testing.T) {
	const rootDir = "/ns-single-resolve"
	var leafCode, entryImports, entryUses strings.Builder
	entryImports.WriteString("import { ")
	for i := range 16 {
		if i > 0 {
			entryImports.WriteString(", ")
		}
		fmt.Fprintf(&leafCode, "export const v%d = { ok: %d };\n", i, i)
		fmt.Fprintf(&entryImports, "v%d", i)
		fmt.Fprintf(&entryUses, "console.log(v%d.ok);\n", i)
	}
	entryImports.WriteString(" } from './barrel';\n")

	files := map[string]string{
		tspath.ResolvePath(rootDir, "leaf.ts"):       leafCode.String(),
		tspath.ResolvePath(rootDir, "ns-target.ts"):  "export const realMember = 1;\n",
		tspath.ResolvePath(rootDir, "barrel.ts"):     "export * from './leaf';\nimport * as sub from './ns-target';\nexport { sub };\n",
		tspath.ResolvePath(rootDir, "primer.ts"):     "import * as all from './barrel'; console.log(all.v0);\n",
		tspath.ResolvePath(rootDir, "consumer.ts"):   entryImports.String() + entryUses.String(),
		tspath.ResolvePath(rootDir, "ns-user.ts"):    "import { v0, sub } from './barrel'; console.log(v0.ok, sub.missing);\n",
		tspath.ResolvePath(rootDir, "tsconfig.json"): `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"}}`,
	}

	fs := hostfs.NewOverlayVFS(osvfs.FS(), files)
	p, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		Host:            hostfs.CreateCompilerHost(rootDir, fs),
		CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue, Module: core.ModuleKindESNext, ModuleResolution: core.ModuleResolutionKindBundler},
		RootFileNames: []string{
			tspath.ResolvePath(rootDir, "leaf.ts"),
			tspath.ResolvePath(rootDir, "ns-target.ts"),
			tspath.ResolvePath(rootDir, "barrel.ts"),
			tspath.ResolvePath(rootDir, "primer.ts"),
			tspath.ResolvePath(rootDir, "consumer.ts"),
			tspath.ResolvePath(rootDir, "ns-user.ts"),
		},
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Prime the barrel's ExportMap cache via primer.ts.
	primerSF := p.GetSourceFile(tspath.ResolvePath(rootDir, "primer.ts"))
	namespace.NamespaceRule.Run(lintprogram.BindContext(rule.RuleContext{SourceFile: primerSF}, p), nil)

	// consumer.ts imports 16 non-namespace values from the cached barrel, all used
	// as member receivers. It must skip attaching expression listeners because none
	// of the imported bindings carry namespace metadata in the cached ExportMap.
	consumerSF := p.GetSourceFile(tspath.ResolvePath(rootDir, "consumer.ts"))
	listeners := namespace.NamespaceRule.Run(lintprogram.BindContext(rule.RuleContext{SourceFile: consumerSF}, p), nil)
	if len(listeners) != 1 || listeners[ast.KindNamespaceExport] == nil {
		t.Fatalf("expected only KindNamespaceExport listener for cached non-namespace barrel imports, got %d", len(listeners))
	}

	// ns-user.ts imports a real namespace re-export ('sub') from the same cached
	// barrel and must still validate and report the missing member 'sub.missing'.
	nsUserSF := p.GetSourceFile(tspath.ResolvePath(rootDir, "ns-user.ts"))
	var diagnostics []rule.RuleDiagnostic
	nsCtx := lintprogram.BindContext(rule.RuleContext{SourceFile: nsUserSF}, p).WithReporter(
		namespace.NamespaceRule.Name, rule.SeverityError,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
	)
	nsListeners := namespace.NamespaceRule.Run(nsCtx, nil)
	var walk func(*ast.Node)
	walk = func(n *ast.Node) {
		if n == nil {
			return
		}
		if fn := nsListeners[n.Kind]; fn != nil {
			fn(n)
		}
		n.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}
	walk(nsUserSF.AsNode())
	if len(diagnostics) != 1 || diagnostics[0].Message.Id != "notFound" || diagnostics[0].Message.Description != "'missing' not found in imported namespace 'sub'." {
		t.Fatalf("ns-user.ts diagnostics = %#v, want single notFound for sub.missing", diagnostics)
	}
}
