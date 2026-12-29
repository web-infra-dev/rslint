package no_mutable_exports_test

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/import/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/import/rules/no_mutable_exports"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/testutil"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestNoMutableExportsRule(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&no_mutable_exports.NoMutableExportsRule,
		[]rule_tester.ValidTestCase{
			// === Direct exports ===
			{Code: `export const count = 1`},
			{Code: `export function getCount() {}`},
			{Code: `export class Counter {}`},
			{Code: `export enum Direction { Up, Down }`},
			{Code: `export interface Foo {}`},
			{Code: `export type Foo = {}`},
			// Multiple const declarations
			{Code: `export const a = 1, b = 2`},
			// Const destructuring
			{Code: `export const { a, b } = obj`},
			{Code: `export const [a, b] = arr`},
			// using (const-like)
			{Code: `export using x = getResource()`},

			// === Default exports ===
			{Code: `export default function getCount() {}`},
			{Code: `export default class Counter {}`},
			// Default export of assignment expression (not a declaration lookup)
			{Code: `export default count = 1`},
			// Default export of literals/expressions
			{Code: `export default 42`},
			{Code: `export default { x: 1 }`},
			{Code: `export default [1, 2, 3]`},
			{Code: `export default () => {}`},

			// === Named exports with const ===
			{Code: "const count = 1\nexport { count }"},
			{Code: "const count = 1\nexport { count as counter }"},
			{Code: "const count = 1\nexport { count as default }"},
			// Const destructuring then named export
			{Code: "const { a } = obj\nexport { a }"},
			{Code: "const [a] = arr\nexport { a }"},
			{Code: "const { a: b } = obj\nexport { b }"},
			{Code: "const { a = 1 } = obj\nexport { a }"},
			{Code: "const { ...rest } = obj\nexport { rest }"},
			{Code: "const [, b] = arr\nexport { b }"},
			{Code: "const { a: { b } } = obj\nexport { b }"},

			// === Default export of const ===
			{Code: "const count = 1\nexport default count"},
			// Parenthesized const (parens stripped)
			{Code: "const x = 1\nexport default (x)"},

			// === Function/class then export ===
			{Code: "function getCount() {}\nexport { getCount }"},
			{Code: "function getCount() {}\nexport { getCount as getCounter }"},
			{Code: "function getCount() {}\nexport default getCount"},
			{Code: "function getCount() {}\nexport { getCount as default }"},
			{Code: "class Counter {}\nexport { Counter }"},
			{Code: "class Counter {}\nexport { Counter as Count }"},
			{Code: "class Counter {}\nexport default Counter"},
			{Code: "class Counter {}\nexport { Counter as default }"},

			// === Enum then export ===
			{Code: "enum Direction { Up, Down }\nexport { Direction }"},

			// === Type-only exports ===
			{Code: "type Foo = {}\nexport type { Foo }"},
			// Type-only specifier: valid even if x is let
			{Code: "let x = 1\nexport { type x }"},

			// === Re-exports (has module specifier, always valid) ===
			{Code: `export { foo } from './foo'`},
			{Code: `export { foo as bar } from './foo'`},
			{Code: `export * from './foo'`},
			{Code: `export * as ns from './foo'`},

			// === Import then re-export by name ===
			{Code: "import { x } from './first'\nexport { x }"},
			{Code: "import { x } from './first'\nexport default x"},

			// === Undeclared identifier (no matching declaration, no report) ===
			{Code: "export { undeclared }"},
			{Code: "export default undeclared"},

			// === Empty export ===
			{Code: "export {}"},

			// === TypeScript: export = ===
			{Code: "const x = 1\nexport = x"},

			// === Mixed specifiers: all const/func (valid) ===
			{Code: "const a = 1\nfunction b() {}\nexport { a, b }"},

			// === Namespace/module: export let inside namespace is NOT an ES module export ===
			{Code: "namespace Foo { export let x = 1 }"},
			{Code: "module Foo { export let x = 1 }"},
			{Code: "declare namespace Foo { export let x: number }"},
			{Code: "declare module 'foo' { export let x: number }"},
			{Code: "namespace A { namespace B { export let x = 1 } }"},

			// === Hoisting boundaries: let/const inside block does NOT hoist ===
			{Code: "{ let x = 1 }\nexport { x }"},
			{Code: "{ const x = 1 }\nexport { x }"},
			{Code: "if (true) { const x = 1 }\nexport { x }"},
			{Code: "switch (1) { case 1: const x = 1; break; }\nexport { x }"},
			// var inside function boundary does NOT hoist to module scope
			{Code: "function foo() { var x = 1 }\nexport { x }"},
			{Code: "const foo = () => { var x = 1 }\nexport { x }"},
			{Code: "(function() { var x = 1 })()\nexport { x }"},

			// === Import bindings (immutable, should NOT report) ===
			{Code: "import x from './first'\nexport { x }"},
			{Code: "import * as x from './first'\nexport { x }"},

			// === Declaration merging: all immutable ===
			{Code: "function Foo() {}\nnamespace Foo { export const bar = 1 }\nexport { Foo }"},
			{Code: "const Foo = 1\nnamespace Foo {}\nexport { Foo }"},
			{Code: "class Foo {}\nnamespace Foo {}\nexport { Foo }"},
			{Code: "enum Foo { A }\nnamespace Foo {}\nexport { Foo }"},

			// === Non-identifier default export expressions (not looked up) ===
			{Code: "let x = 1\nexport default x + 1"},
			{Code: "let x = 1\nexport default foo(x)"},
			{Code: "let x = 1\nexport default x!"},
			{Code: "let x = 1\nexport default x as number"},
			{Code: "let x = 1\nexport default x satisfies number"},

			// === CommonJS (not handled by this rule) ===
			{Code: "var x = 1\nmodule.exports = x"},
			{Code: "let x = 1\nmodule.exports = { x }"},

			// === String literal export name with const ===
			{Code: `const x = 1; export { x as "foo-bar" }`},

			// === Ambient globals declared via `declare var` in lib.d.ts ===
			{Code: `export default Object;`},
			{Code: `export { Object };`},
			{Code: `export default Array;`},
		},
		[]rule_tester.InvalidTestCase{
			// === Direct export let/var ===
			{
				Code: `export let count = 1`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 8},
				},
			},
			{
				Code: `export var count = 1`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 8},
				},
			},
			// Multiple declarations in one statement (single error on the declaration list)
			{
				Code: `export let a = 1, b = 2`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 8},
				},
			},
			{
				Code: `export var a = 1, b = 2`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 8},
				},
			},
			// Direct export with destructuring
			{
				Code: `export let { a, b } = obj`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 8},
				},
			},
			{
				Code: `export var { a, b } = obj`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 8},
				},
			},
			{
				Code: `export let [a, b] = arr`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 8},
				},
			},
			{
				Code: `export var [a, b] = arr`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 8},
				},
			},
			// TypeScript: let with type annotation
			{
				Code: `export let x: string = "hello"`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 8},
				},
			},
			// TypeScript: declare let export
			{
				Code: `export declare let x: number`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 16},
				},
			},

			// === Named exports referencing let/var ===
			{
				Code: "let count = 1\nexport { count }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			{
				Code: "var count = 1\nexport { count }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			// Named export with alias
			{
				Code: "let count = 1\nexport { count as counter }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			{
				Code: "var count = 1\nexport { count as counter }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			// Named export as default
			{
				Code: "let count = 1\nexport { count as default }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},

			// === Default export of let/var ===
			{
				Code: "let count = 1\nexport default count",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			{
				Code: "var count = 1\nexport default count",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			// Uninitialized let/var
			{
				Code: "let x\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			{
				Code: "var x\nexport default x",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},

			// === Destructuring then named/default export ===
			// Object destructuring with let
			{
				Code: "let { a } = obj\nexport { a }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			// Array destructuring with let
			{
				Code: "let [a] = arr\nexport { a }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			// Nested destructuring with var
			{
				Code: "var { a: { b } } = obj\nexport { b }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			// Destructured var then default export
			{
				Code: "var { x } = obj\nexport default x",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			// Rest destructuring with let
			{
				Code: "let { ...rest } = obj\nexport { rest }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			// Renamed destructuring with let
			{
				Code: "let { a: b } = obj\nexport { b }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			// Default value destructuring with var
			{
				Code: "var { a = 1 } = obj\nexport { a }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			// Array destructuring with skip + let
			{
				Code: "let [, b] = arr\nexport { b }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			// Array rest destructuring with var
			{
				Code: "var [a, ...rest] = arr\nexport { rest }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			// Deeply nested destructuring
			{
				Code: "let { a: { b: [c] } } = obj\nexport { c }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},

			// === Multiple errors ===
			// Multiple specifiers from separate declarations
			{
				Code: "let a = 1\nlet b = 2\nexport { a, b }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
					{MessageId: "noMutableExports", Line: 2, Column: 1},
				},
			},
			// Mixed specifiers: only the let one is reported
			{
				Code: "let a = 1\nconst b = 2\nexport { a, b }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			// Same variable exported via direct + named → two errors on same declaration
			{
				Code: "export let x = 1\nexport { x as y }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 8},
					{MessageId: "noMutableExports", Line: 1, Column: 8},
				},
			},
			// Same variable exported as multiple aliases
			{
				Code: "let x = 1\nexport { x, x as y, x as z }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
					{MessageId: "noMutableExports", Line: 1, Column: 1},
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},

			// === Declaration after export (var hoists) ===
			{
				Code: "export { x }\nvar x = 1",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 2, Column: 1},
				},
			},

			// === ES2022: string literal export name with let ===
			{
				Code: `let x = 1; export { x as "foo-bar" }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			// Type assertion doesn't change mutability (still let)
			{
				Code: "let x = 1 as const\nexport default x",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},

			// === Hoisted var (var inside block hoists to module scope) ===
			{
				Code: "{ var x = 1 }\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports"},
				},
			},
			{
				Code: "if (true) { var x = 1 }\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports"},
				},
			},
			{
				Code: "for (var x = 0; x < 1; x++) {}\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports"},
				},
			},
			{
				Code: "for (var x of []) {}\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports"},
				},
			},
			{
				Code: "for (var x in {}) {}\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports"},
				},
			},
			{
				Code: "try { var x = 1 } catch {}\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports"},
				},
			},
			{
				Code: "{ { { var x = 1 } } }\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports"},
				},
			},
			{
				Code: "{ var x = 1 }\nexport default x",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports"},
				},
			},
			// switch / while / do-while / label / else / catch / finally
			{
				Code:   "switch (1) { case 1: var x = 1; break; }\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports"}},
			},
			{
				Code:   "while (false) { var x = 1 }\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports"}},
			},
			{
				Code:   "do { var x = 1 } while (false)\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports"}},
			},
			{
				Code:   "label: var x = 1\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports"}},
			},
			{
				Code:   "if (false) {} else { var x = 1 }\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports"}},
			},
			{
				Code:   "try {} catch (e) { var x = 1 }\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports"}},
			},
			{
				Code:   "try {} finally { var x = 1 }\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports"}},
			},
			// Hoisted var with alias
			{
				Code:   "if (true) { var x = 1 }\nexport { x as y }",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports"}},
			},
			// Hoisted var with default export
			{
				Code:   "switch (1) { default: var x = 1 }\nexport default x",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports"}},
			},
			// Hoisted destructured var resolved via symbol BindingElement
			{
				Code:   "if (true) { var { x } = obj }\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports"}},
			},
			// Single-file import-equals alias merged with local let/var
			{
				Code:   "namespace NS { export interface Foo {} }\nimport Foo = NS.Foo;\nlet Foo = 1;\nexport default Foo;",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports", Line: 3, Column: 1}},
			},
			{
				Code:   "namespace NS { export interface Foo {} }\nimport Foo = NS.Foo;\nlet Foo = 1;\nexport { Foo };",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports", Line: 3, Column: 1}},
			},
			{
				Code:   "namespace NS { export interface Foo {} }\nimport Foo = NS.Foo;\nlet Foo = 1;\nexport { Foo as Bar };",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports", Line: 3, Column: 1}},
			},
			{
				Code:   "namespace NS { export interface Foo {} }\nimport Foo = NS.Foo;\nlet Foo = 1;\nexport { Foo as default };",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports", Line: 3, Column: 1}},
			},

			// === Declaration merging: mutable binding ===
			{
				Code:   "var Foo = 1\nnamespace Foo {}\nexport { Foo }",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports"}},
			},
			{
				Code:   "let Foo: any\ninterface Foo {}\nexport { Foo }",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports"}},
			},

			// === declare var/let (ambient but mutable binding) ===
			{
				Code:   "declare var x: number\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports"}},
			},
			{
				Code:   "declare let x: number\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports"}},
			},

			// === var redeclaration ===
			{
				Code:   "var x = 1\nvar x = 2\nexport { x }",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noMutableExports"}},
			},

			// === Parenthesized export default ===
			{
				Code: "let x = 1\nexport default (x)",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			{
				Code: "let x = 1\nexport default (((x)))",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
			// Local mutable binding shadowing a global builtin must still report
			{
				Code: "var Object = 1\nexport default Object",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noMutableExports", Line: 1, Column: 1},
				},
			},
		},
	)
}

func TestNoMutableExportsCrossFile(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	exporterPath := tspath.ResolvePath(rootDir.Dir, "mutable_exporter.ts")
	scriptPath := tspath.ResolvePath(rootDir.Dir, "mutable_script_global.ts")
	consumerPath := tspath.ResolvePath(rootDir.Dir, "mutable_consumer.ts")
	padding := strings.Repeat("// padding comment so foreign offsets exceed consumer length\n", 8)
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
		exporterPath: padding + "export let exportedLet = 1;\nexport var exportedVar = 2;\n",
		scriptPath:   padding + "var scriptGlobal = 1;\n",
		consumerPath: `import { exportedLet, exportedVar } from "./mutable_exporter";
export { exportedLet, exportedVar };
export default exportedLet;
export { Object };
export { scriptGlobal };
`,
	})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatal(err)
	}
	typed := lintprogram.NewFromCompiler(program)

	lintFile := func(filePath string) []rule.RuleDiagnostic {
		var diags []rule.RuleDiagnostic
		testutil.LintProgram(t, testutil.LintProgramOptions{
			Program: typed,
			Files:   []string{filePath},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     no_mutable_exports.NoMutableExportsRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return no_mutable_exports.NoMutableExportsRule.Run(ctx, nil)
					},
				}}
			},
			OnDiagnostic: func(d rule.RuleDiagnostic) {
				diags = append(diags, d)
			},
		})
		return diags
	}

	if got := lintFile(consumerPath); len(got) != 0 {
		t.Fatalf("re-exporting imported/global/script bindings reported %d diagnostics, want 0: %+v", len(got), got)
	}
	if got := lintFile(exporterPath); len(got) != 2 {
		t.Fatalf("exporter reported %d diagnostics, want 2: %+v", len(got), got)
	}
}

func TestNoMutableExportsReExportCycle(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	throughPath := tspath.ResolvePath(rootDir.Dir, "through.ts")
	barrelPath := tspath.ResolvePath(rootDir.Dir, "barrel.ts")
	selfCyclePath := tspath.ResolvePath(rootDir.Dir, "self_cycle.ts")
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
		throughPath: `import {counter as current} from './barrel';
export let {counter} = {counter: 0};
export {current};
`,
		barrelPath: `export {counter} from './through';
`,
		selfCyclePath: `import {counter as current} from './self_cycle';
export let {counter} = {counter: 0};
export {current, current as aliased};
export default current;
`,
	})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatal(err)
	}
	typed := lintprogram.NewFromCompiler(program)

	lintFile := func(filePath string) []rule.RuleDiagnostic {
		var diags []rule.RuleDiagnostic
		testutil.LintProgram(t, testutil.LintProgramOptions{
			Program: typed,
			Files:   []string{filePath},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     no_mutable_exports.NoMutableExportsRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return no_mutable_exports.NoMutableExportsRule.Run(ctx, nil)
					},
				}}
			},
			OnDiagnostic: func(d rule.RuleDiagnostic) {
				diags = append(diags, d)
			},
		})
		return diags
	}

	if got := lintFile(throughPath); len(got) != 1 {
		t.Fatalf("through.ts reported %d diagnostics, want 1: %+v", len(got), got)
	}
	if got := lintFile(barrelPath); len(got) != 0 {
		t.Fatalf("barrel.ts reported %d diagnostics, want 0: %+v", len(got), got)
	}
	if got := lintFile(selfCyclePath); len(got) != 1 {
		t.Fatalf("self_cycle.ts reported %d diagnostics, want 1: %+v", len(got), got)
	}
}

func TestNoMutableExportsMergedTypeImportWithLocalVar(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	typesPath := tspath.ResolvePath(rootDir.Dir, "merged_types.ts")
	cases := []struct {
		name     string
		fileName string
		code     string
		want     int
	}{
		{
			name:     "import type merged with let export default",
			fileName: "merged_default.ts",
			code:     "import type { Foo } from './merged_types';\nlet Foo = 1;\nexport default Foo;\n",
			want:     1,
		},
		{
			name:     "import type merged with let export named alias",
			fileName: "merged_alias.ts",
			code:     "import type { Foo } from './merged_types';\nlet Foo = 1;\nexport { Foo as Bar };\n",
			want:     1,
		},
		{
			name:     "import type merged with let export as default",
			fileName: "merged_as_default.ts",
			code:     "import type { Foo } from './merged_types';\nlet Foo = 1;\nexport { Foo as default };\n",
			want:     1,
		},
		{
			name:     "import type merged with let export shorthand",
			fileName: "merged_shorthand.ts",
			code:     "import type { Foo } from './merged_types';\nlet Foo = 1;\nexport { Foo };\n",
			want:     1,
		},
		{
			name:     "inline type specifier merged with destructured let",
			fileName: "merged_destructured.ts",
			code:     "import { type Foo } from './merged_types';\ndeclare const obj: { Foo: number };\nlet { Foo } = obj;\nexport { Foo };\nexport default Foo;\n",
			want:     2,
		},
		{
			name:     "value-syntax type-only target merged with block-hoisted var",
			fileName: "merged_hoisted_var.ts",
			code:     "import { Foo } from './merged_types';\nif (true) { var Foo = 1; }\nexport { Foo as Bar };\nexport default Foo;\n",
			want:     2,
		},
		{
			name:     "pure type import without local let stays valid",
			fileName: "merged_pure_type.ts",
			code:     "import type { Foo } from './merged_types';\nexport { Foo };\n",
			want:     0,
		},
	}

	files := map[string]string{
		typesPath: "export interface Foo { value: number; }\n",
	}
	filePaths := make([]string, len(cases))
	for i, tc := range cases {
		p := tspath.ResolvePath(rootDir.Dir, tc.fileName)
		filePaths[i] = p
		files[p] = tc.code
	}

	fs := hostfs.NewOverlayVFS(rootDir.FS, files)
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatal(err)
	}
	typed := lintprogram.NewFromCompiler(program)

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var diags []rule.RuleDiagnostic
			testutil.LintProgram(t, testutil.LintProgramOptions{
				Program: typed,
				Files:   []string{filePaths[i]},
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:     no_mutable_exports.NoMutableExportsRule.Name,
						Severity: rule.SeverityError,
						Run: func(ctx rule.RuleContext) rule.RuleListeners {
							return no_mutable_exports.NoMutableExportsRule.Run(ctx, nil)
						},
					}}
				},
				OnDiagnostic: func(d rule.RuleDiagnostic) {
					diags = append(diags, d)
				},
			})
			if len(diags) != tc.want {
				t.Fatalf("reported %d diagnostics, want %d: %+v", len(diags), tc.want, diags)
			}
		})
	}
}

func TestNoMutableExportsSourceOnlyFallback(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "source_only_mutable.ts")
	code := `function fn() {}
class Cls {}
enum Kind { A }
interface Shape { x: number }
const immutable = 1;
let mutableA = 1;
var mutableB = 2;
export { fn, Cls, Kind, Shape, immutable, mutableA };
export default mutableB;
`
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatal(err)
	}
	sourceOnly := lintprogram.NewSourceOnlyFromCompiler(program)

	var diags []rule.RuleDiagnostic
	testutil.LintProgram(t, testutil.LintProgramOptions{
		Program: sourceOnly,
		Files:   []string{filePath},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     no_mutable_exports.NoMutableExportsRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					if ctx.TypeChecker != nil {
						t.Fatal("expected nil TypeChecker in source-only mode")
					}
					return no_mutable_exports.NoMutableExportsRule.Run(ctx, nil)
				},
			}}
		},
		OnDiagnostic: func(d rule.RuleDiagnostic) {
			diags = append(diags, d)
		},
	})
	if len(diags) != 2 {
		t.Fatalf("source-only fallback reported %d diagnostics, want 2: %+v", len(diags), diags)
	}
}
