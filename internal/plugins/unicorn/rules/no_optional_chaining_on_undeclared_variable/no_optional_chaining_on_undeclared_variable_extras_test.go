package no_optional_chaining_on_undeclared_variable_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_optional_chaining_on_undeclared_variable"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func TestNoOptionalChainingOnUndeclaredVariableExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&no_optional_chaining_on_undeclared_variable.NoOptionalChainingOnUndeclaredVariableRule,
		[]rule_tester.ValidTestCase{
			// Hoisted and lexical declarations
			{Code: `foo?.bar; var foo = {};`, FileName: "file.js"},
			{Code: `foo?.(); function foo() {}`, FileName: "file.js"},
			{Code: `const f = function foo() { foo?.bar; };`, FileName: "file.js"},
			{Code: `const C = class foo { m() { foo?.bar; } };`, FileName: "file.js"},
			{Code: `const C = class foo { static x = foo?.bar; };`, FileName: "file.js"},
			{Code: `try {} catch (foo) { foo?.bar; }`, FileName: "file.js"},
			{Code: `try {} catch ({foo}) { foo?.bar; }`, FileName: "file.js"},
			{Code: `function f([foo]) { foo?.bar; }`, FileName: "file.js"},
			{Code: `let foo = foo?.bar;`, FileName: "file.js"},
			{Code: `for (let foo of foo?.bar) {}`, FileName: "file.js"},
			{Code: `function f(foo, a = foo?.bar) {}`, FileName: "file.js"},
			{Code: `const foo = {}; function f(a = foo?.bar) { const foo = {}; }`, FileName: "file.js"},
			{Code: `const foo = {}; const obj = { [foo?.bar]() { const foo = {}; } };`, FileName: "file.js"},
			{Code: `const obj = { [(() => { const foo = {}; return foo?.bar; })()]() { const foo = {}; } };`, FileName: "file.js"},
			{Code: `class C { static { var foo = {}; foo?.bar; } }`, FileName: "file.js"},
			{Code: `export default function foo() {} foo?.bar;`, FileName: "file.js"},
			{Code: `export default class foo {} foo?.bar;`, FileName: "file.js"},
			{Code: `export const foo = {}; foo?.bar;`, FileName: "file.js"},
			{Code: `const {a: foo} = obj; foo?.bar;`, FileName: "file.js"},
			{Code: `const [foo] = arr; foo?.bar;`, FileName: "file.js"},
			{Code: `for (const foo of arr) { foo?.bar; }`, FileName: "file.js"},
			{Code: `for (var foo of arr) {} foo?.bar;`, FileName: "file.js"},
			{Code: `using foo = getRes(); foo?.bar;`, FileName: "file.ts"},
			{Code: `async function f() { await using foo = getRes(); foo?.bar; }`, FileName: "file.ts"},

			// Implicit arguments and CommonJS wrapper globals
			{Code: `function f() { arguments?.[0]; }`, FileName: "file.js"},
			{Code: `const f = function() { arguments?.[0]; };`, FileName: "file.js"},
			{Code: `function f() { /* global arguments: off */ arguments?.[0]; }`, FileName: "file.js"},
			{Code: `function f(a = arguments?.[0]) {}`, FileName: "file.js"},
			{Code: `function f() { const g = () => arguments?.[0]; }`, FileName: "file.js"},
			{Code: `function f() { const obj = { [arguments?.[0]]() {} }; }`, FileName: "file.js"},
			{Code: `const obj = { [(function() { return arguments?.[0]; })()]() {} };`, FileName: "file.js"},
			{Code: `var arguments = ["a"]; const obj = { [arguments?.[0]]() {} };`, FileName: "file.js", LanguageOptions: rule.LanguageOptions{SourceType: "script"}},
			{Code: `declare const arguments: any; class C { [arguments?.[0]]() {} }`, FileName: "file.ts"},
			{Code: `function f() { class C { @(arguments?.[0]) method() {} } }`, FileName: "file.ts"},
			{Code: `function f() { class C { method(@(arguments?.[0]) x: any) {} } }`, FileName: "file.ts"},
			{Code: `class C { @dec method(x = arguments?.[0]) {} }`, FileName: "file.ts"},
			{Code: `class C { constructor() { arguments?.[0]; } }`, FileName: "file.js"},
			{Code: `class C { get x() { return arguments?.[0]; } }`, FileName: "file.js"},
			{Code: `class C { set x(v) { arguments?.[0]; } }`, FileName: "file.js"},
			{Code: `class C { m() { arguments?.[0]; } }`, FileName: "file.js"},
			{Code: "function f() {\n\tenum E { Size = arguments?.length }\n\treturn E.Size;\n}", FileName: "file.ts"},
			{Code: `function f() { namespace N { export const x = arguments?.length; } }`, FileName: "file.ts"},
			{Code: `function f() { interface I { [arguments?.length]: number } }`, FileName: "file.ts"},
			{Code: `function f() { class C { static { arguments?.[0]; } } }`, FileName: "file.ts"},
			{Code: `function f() { class C { x = arguments?.[0]; } }`, FileName: "file.ts"},
			{Code: `class C { #foo = 1; m() { this.#foo?.bar; } }`, FileName: "file.js"},
			{Code: `class C { #bar = 1; m(foo) { foo.#bar?.baz; } }`, FileName: "file.js"},
			{Code: `class C { method(x: any, y = x?.bar) {} }`, FileName: "file.ts"},
			{Code: `arguments?.[0];`, FileName: "file.cjs"},
			{Code: `require?.resolve;`, FileName: "file.cjs"},
			{Code: `module?.exports;`, FileName: "file.cjs"},
			{Code: `exports?.foo;`, FileName: "file.cjs"},
			{Code: `global?.foo;`, FileName: "file.cjs"},
			{Code: `require?.resolve;`, FileName: "file.cts", LanguageOptions: rule.LanguageOptions{SourceType: "commonjs"}},

			// Globals, inline directives, and ECMAScript editions
			{Code: `/* global foo */ foo?.bar;`, FileName: "file.js"},
			{Code: `/* global foo: writable */ foo?.bar;`, FileName: "file.js"},
			{Code: `foo?.bar;`, FileName: "file.js", Globals: map[string]any{"foo": "writable"}},
			{Code: `/* global foo: off */ const foo = {}; foo?.bar;`, FileName: "file.js"},
			{Code: `Math?.abs;`, FileName: "file.js"},
			{Code: `Temporal?.Now;`, FileName: "file.js"},
			{Code: `let foo; fo\u006f?.bar;`, FileName: "file.js"},
			{Code: `let foo; /** @type {any} */ (foo)?.bar;`, FileName: "file.js"},
			// JSDoc @import colliding with an authored runtime import in either order
			{Code: "/** @import { join } from 'node:path' */\nimport { join } from 'node:path';\njoin?.('a', 'b');", FileName: "file.js"},
			{Code: "import { join } from 'node:path';\n/** @import { join } from 'node:path' */\njoin?.('a', 'b');", FileName: "file.js"},
			{Code: "/** @import { join } from 'node:path' */\nimport join from 'node:path';\njoin?.('a', 'b');", FileName: "file.js"},
			{Code: "/** @import { join } from 'node:path' */\nimport * as join from 'node:path';\njoin?.('a', 'b');", FileName: "file.js"},
			{Code: "/** @import { join } from 'node:path' */\nimport { resolve as join } from 'node:path';\njoin?.('a', 'b');", FileName: "file.js"},
			// Declarations used inside their own ambient augmentation block
			{
				Code:     "export {};\ndeclare global {\n\tconst keys: { readonly id: unique symbol };\n\tinterface Item { [keys?.id]: number; }\n}",
				FileName: "file.ts",
			},
			{
				Code:     "export {};\ndeclare module \"foo\" {\n\tconst keys: { readonly id: unique symbol };\n\tinterface Item { [keys?.id]: number; }\n}",
				FileName: "file.ts",
			},
			// Outer module bindings remain visible inside a sibling augmentation block
			{
				Code:     "export const keys = { id: 'id' } as const;\ndeclare global { const keys: { id: 'id' }; }\ndeclare global { interface Item { [keys?.id]: number; } }",
				FileName: "file.ts",
			},
			{
				Code:     "export const keys = { id: 'id' } as const;\ndeclare global { interface Item { [keys?.id]: number; } }\ndeclare global { const keys: { id: 'id' }; }",
				FileName: "file.ts",
			},
			{
				Code:     "export const keys = { id: 'id' } as const;\ndeclare global { interface Item { [keys?.id]: number; } }",
				FileName: "file.ts",
			},
			{
				Code:     "import { keys } from './keys';\ndeclare global { const keys: { id: 'id' }; }\ndeclare global { interface Item { [keys?.id]: number; } }",
				FileName: "file.ts",
			},
			{
				Code:     "namespace keys { export type T = number; }\nexport {};\ndeclare global { const keys: { id: 'id' }; }\ndeclare global { interface Item { [keys?.id]: number; } }",
				FileName: "file.ts",
			},
			{
				Code:     "export const keys = { id: 'id' } as const;\ndeclare module \"foo\" { const keys: { id: 'id' }; }\ndeclare module \"foo\" { interface Item { [keys?.id]: number; } }",
				FileName: "file.ts",
			},
			// Nested namespaces inside sibling augmentations preserve intermediate declarations
			{
				Code:     "export {};\ndeclare global { namespace N { const keys: { id: 'id' }; } }\ndeclare global {\n\tconst keys: { id: 'id' };\n\tnamespace N { interface Item { [keys?.id]: number; } }\n}",
				FileName: "file.ts",
			},
			{
				Code:     "export {};\ndeclare global {\n\tconst keys: { id: 'id' };\n\tnamespace N { interface Item { [keys?.id]: number; } }\n}\ndeclare global { namespace N { const keys: { id: 'id' }; } }",
				FileName: "file.ts",
			},
			{
				Code:     "export {};\ndeclare global {\n\tconst keys: { id: 'id' };\n\tnamespace N { interface Item { [keys?.id]: number; } }\n}",
				FileName: "file.ts",
			},
			{
				Code:     "export {};\ndeclare global { namespace A.B { const keys: { id: 'id' }; } }\ndeclare global {\n\tconst keys: { id: 'id' };\n\tnamespace A.B { interface Item { [keys?.id]: number; } }\n}",
				FileName: "file.ts",
			},
			// Type-only namespace binding in an intermediate augmentation or at file scope
			{
				Code:     "export {};\ndeclare global { namespace N { const keys: { id: 'id' }; } }\ndeclare global {\n\tnamespace keys { export type T = number; }\n\tnamespace N { interface Item { [keys?.id]: number; } }\n}",
				FileName: "file.ts",
			},
			{
				Code:     "export {};\ndeclare global {\n\tnamespace keys { export type T = number; }\n\tnamespace N { interface Item { [keys?.id]: number; } }\n}\ndeclare global { namespace N { const keys: { id: 'id' }; } }",
				FileName: "file.ts",
			},
			{
				Code:     "export {};\nnamespace keys { export type T = number; }\ndeclare global { namespace N { const keys: { id: 'id' }; } }\ndeclare global {\n\tnamespace N { interface Item { [keys?.id]: number; } }\n}",
				FileName: "file.ts",
			},

			// Non-identifier / non-member optional chain bases
			{Code: `import.meta?.url;`, FileName: "file.js"},
			{Code: `function f() { new.target?.name; }`, FileName: "file.js"},
			{Code: `(foo ?? bar)?.baz;`, FileName: "file.js"},
			{Code: `(cond ? foo : bar)?.baz;`, FileName: "file.js"},
			{Code: `(0, foo)?.bar;`, FileName: "file.js"},
			{Code: `new Foo()?.bar;`, FileName: "file.js"},
			{Code: `async function f() { (await foo)?.bar; }`, FileName: "file.js"},
			{Code: `(foo().bar)?.baz;`, FileName: "file.js"},
			{Code: `foo.a().b?.c;`, FileName: "file.js"},
			{Code: `(foo.a)().b?.c;`, FileName: "file.js"},
			{Code: `class C extends B { m() { super[foo]?.bar; } }`, FileName: "file.js"},

			// TypeScript value-bearing and merged declarations
			{Code: `declare const foo: any; foo?.bar;`, FileName: "file.ts"},
			{Code: `declare function foo(): void; foo?.();`, FileName: "file.ts"},
			{Code: `function foo(): void; function foo() {} foo?.();`, FileName: "file.ts"},
			{Code: `enum foo { A } foo?.A;`, FileName: "file.ts"},
			{Code: `const enum foo { A } foo?.A;`, FileName: "file.ts"},
			{Code: `enum E { foo = 1, bar = foo?.toString() }`, FileName: "file.ts"},
			{Code: `abstract class foo {} foo?.bar;`, FileName: "file.ts"},
			{Code: `namespace foo { export const x = 1; } foo?.x;`, FileName: "file.ts"},
			{Code: `namespace foo { export type T = number; } foo?.x;`, FileName: "file.ts"},
			{Code: `namespace foo {} foo?.x;`, FileName: "file.ts"},
			{Code: `declare namespace foo { export type T = number; } foo?.x;`, FileName: "file.ts"},
			{Code: `declare namespace foo { export const x: number; } foo?.x;`, FileName: "file.ts"},
			{Code: `import foo = require("foo"); foo?.bar;`, FileName: "file.ts"},
			{Code: `import foo from "foo"; foo?.bar;`, FileName: "file.ts"},
			{Code: `import * as foo from "foo"; foo?.bar;`, FileName: "file.ts"},
			{Code: `import defer * as foo from "foo"; foo?.bar;`, FileName: "file.ts"},
			{Code: `import source foo from "foo"; foo?.bar;`, FileName: "file.ts"},
			{Code: `import {foo as bar} from "foo"; bar?.x;`, FileName: "file.ts"},
			{Code: `import foo, {type bar} from "foo"; foo?.x;`, FileName: "file.ts"},
			{Code: `import type {foo} from "foo"; const foo = {}; foo?.bar;`, FileName: "file.ts"},
			{Code: `const foo = {}; import type {foo} from "foo"; foo?.bar;`, FileName: "file.ts"},
			{Code: `import type {foo} from "foo"; function foo() {} foo?.bar;`, FileName: "file.ts"},
			{
				Code:     `import type {foo} from "foo"; foo?.bar;`,
				FileName: "file.ts",
				Globals:  map[string]any{"foo": "readonly"},
			},
			{Code: `const foo = {}; { type foo = {}; foo?.bar; }`, FileName: "file.ts"},
			{Code: `import {foo} from "bar"; { type foo = {}; foo?.bar; }`, FileName: "file.ts"},
			{Code: `const foo = {}; function f<foo>() { foo?.bar; }`, FileName: "file.ts"},
			{Code: `const foo = {}; class C { method(@(foo?.dec) x: any, foo: any) {} }`, FileName: "file.ts"},
			// Difference from upstream: in script mode, a type-only declaration does not erase a built-in, inline, or configured global.
			{
				Code:            `type foo = {}; foo?.bar;`,
				FileName:        "file.ts",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Globals:         map[string]any{"foo": "readonly"},
			},
			{
				Code:            `interface foo {} foo?.bar;`,
				FileName:        "file.ts",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Globals:         map[string]any{"foo": "readonly"},
			},
			{
				Code:            `/* global foo */ type foo = {}; foo?.bar;`,
				FileName:        "file.ts",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			{
				Code:            `type Math = {}; Math?.abs;`,
				FileName:        "file.ts",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			// Difference from upstream: merged namespaces share their exported bindings across blocks.
			{Code: `namespace N { export const foo = 1; } namespace N { foo?.bar; }`, FileName: "file.ts"},
		},
		[]rule_tester.InvalidTestCase{
			// Wrapper forms and nested optional chains
			{
				Code:     `((foo))?.bar;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 3, 1, 6)},
			},
			{
				Code:     `foo!?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `(foo satisfies Foo)?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `(<Foo>foo)?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 7, 1, 10)},
			},
			{
				Code:     `foo?.<string>();`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `foo.bar?.<string>();`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `foo<string>?.();`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `foo.bar<string>?.();`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `(foo?.bar)<string>?.();`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `foo?.bar()?.baz;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `(foo?.bar)()?.baz;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `(foo.bar as Foo)?.baz;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `(foo as Foo).bar?.baz;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `foo?.bar!.baz?.qux;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `(foo?.bar)!.baz?.qux;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `(foo?.bar!)?.baz;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `(foo?.bar<string>)?.baz;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `((foo as Foo)?.bar).baz?.qux;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 3, 1, 6)},
			},
			{
				Code:     `(foo?.bar)().baz?.qux;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `(foo?.bar())?.baz;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `((foo?.bar).baz)?.qux;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 3, 1, 6)},
			},
			{
				Code:     `(foo?.())?.bar;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `(foo?.()).bar?.baz;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `/** @type {any} */ (foo)?.bar;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 21, 1, 24)},
			},
			{
				Code:     `/** @satisfies {any} */ (foo)?.bar;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 26, 1, 29)},
			},
			{
				Code:     `/** @type {any} */ (foo?.bar)?.baz;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 21, 1, 24)},
			},
			{
				Code:     `foo.bar[baz].qux?.();`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `foo[a]?.[b]?.[c];`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `(foo[a]?.[b])?.[c];`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `foo.bar?.()?.baz?.();`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `(((foo as A) satisfies B)!<string>).bar?.baz;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 4, 1, 7)},
			},
			{
				Code:     `(((foo?.a as A) satisfies B)!<string>)?.b;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 4, 1, 7)},
			},
			{
				Code:     `(foo.a)?.b;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `class C { #bar = 1; m() { foo.#bar?.baz; } }`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 27, 1, 30)},
			},
			{
				Code:     `class C { #foo = 1; m() { foo?.bar; } }`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 27, 1, 30)},
			},
			{
				Code:     `const {foo: bar} = obj; foo?.bar;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 25, 1, 28)},
			},
			{
				Code:     `for (const foo of arr) {} foo?.bar;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 27, 1, 30)},
			},
			{
				Code:     `export default (class foo {}); foo?.bar;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 32, 1, 35)},
			},
			{
				Code:     `export default (function foo() {}); foo?.bar;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 37, 1, 40)},
			},
			{
				Code:     `foo?.bar; export {foo};`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `import {foo as bar} from "foo"; foo?.x;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 33, 1, 36)},
			},
			{
				Code:     `import type {foo as bar} from "foo"; bar?.x;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("bar", 1, 38, 1, 41)},
			},
			{
				Code:     `{ namespace foo { export const x = 1; } } foo?.x;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 43, 1, 46)},
			},

			// Multiple independent undeclared chains in one expression
			{
				Code:     `foo[bar?.x]?.baz;`,
				FileName: "file.js",
				Errors: []rule_tester.InvalidTestCaseError{
					undeclaredError("foo", 1, 1, 1, 4),
					undeclaredError("bar", 1, 5, 1, 8),
				},
			},
			{
				Code:     `(foo?.a)[bar?.b]?.c;`,
				FileName: "file.js",
				Errors: []rule_tester.InvalidTestCaseError{
					undeclaredError("foo", 1, 2, 1, 5),
					undeclaredError("bar", 1, 10, 1, 13),
				},
			},
			{
				Code:     `foo?.(bar?.baz);`,
				FileName: "file.js",
				Errors: []rule_tester.InvalidTestCaseError{
					undeclaredError("foo", 1, 1, 1, 4),
					undeclaredError("bar", 1, 7, 1, 10),
				},
			},
			{
				Code:     `let foo; foo?.(bar?.baz);`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("bar", 1, 16, 1, 19)},
			},

			// Contexts that still throw ReferenceError
			{
				Code:     `typeof foo?.bar;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 8, 1, 11)},
			},
			{
				Code:     `delete foo?.bar;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 8, 1, 11)},
			},
			{
				Code:     `async function f() { await foo?.bar; }`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 28, 1, 31)},
			},
			{
				Code:     `new (foo?.bar)();`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 6, 1, 9)},
			},
			{
				Code:     `const el = <div prop={foo?.bar} />;`,
				FileName: "file.tsx",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 23, 1, 26)},
			},
			{
				Code:            `with (obj) { foo?.bar; }`,
				FileName:        "file.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors:          []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 14, 1, 17)},
			},

			// Globals, editions, and implicit arguments edge cases
			{
				Code:     `window?.foo;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("window", 1, 1, 1, 7)},
			},
			{
				Code:     `console?.log;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("console", 1, 1, 1, 8)},
			},
			{
				Code:     `/* global globalThis: off */ globalThis?.foo;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("globalThis", 1, 30, 1, 40)},
			},
			{
				Code:     `/* global foo */ /* global foo: off */ foo?.bar;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 40, 1, 43)},
			},
			{
				Code:     `globalThis?.foo;`,
				FileName: "file.js",
				Globals:  map[string]any{"globalThis": "off"},
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("globalThis", 1, 1, 1, 11)},
			},
			{
				Code:     `foo?.bar;`,
				FileName: "file.js",
				Globals:  map[string]any{"foo": "off"},
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:            `Temporal?.Now;`,
				FileName:        "file.js",
				LanguageOptions: rule.LanguageOptions{ECMAVersion: 2020},
				Errors:          []rule_tester.InvalidTestCaseError{undeclaredError("Temporal", 1, 1, 1, 9)},
			},
			{
				Code:     `arguments?.[0];`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("arguments", 1, 1, 1, 10)},
			},
			{
				Code:     `const f = () => arguments?.[0];`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("arguments", 1, 17, 1, 26)},
			},
			{
				Code:     `class C { [arguments?.[0]]() {} }`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("arguments", 1, 12, 1, 21)},
			},
			{
				Code:     `const obj = { [arguments?.[0]]() {} };`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("arguments", 1, 16, 1, 25)},
			},
			{
				Code:     `const obj = { [foo?.bar]() { const foo = {}; } };`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 16, 1, 19)},
			},
			{
				Code:     `class C { [foo?.bar]() { const foo = {}; } }`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 12, 1, 15)},
			},
			{
				Code:     `class C { get [foo?.bar]() { const foo = {}; } }`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 16, 1, 19)},
			},
			{
				Code:     `class C { set [foo?.bar](v) { const foo = {}; } }`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 16, 1, 19)},
			},
			{
				Code:     `const obj = { [(() => foo?.bar)()]() { const foo = {}; } };`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 23, 1, 26)},
			},
			{
				Code:     `const obj = { [foo?.bar](foo) {} };`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 16, 1, 19)},
			},
			{
				Code:     `class C { static { var foo = 1; } m() { foo?.bar; } }`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 41, 1, 44)},
			},
			{
				Code:     `class C { static { arguments?.[0]; } }`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("arguments", 1, 20, 1, 29)},
			},
			{
				Code:     `class C { x = arguments?.[0]; }`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("arguments", 1, 15, 1, 24)},
			},
			{
				Code:     `enum E { Size = arguments?.length }`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("arguments", 1, 17, 1, 26)},
			},
			{
				Code:     `namespace N { export const x = arguments?.length; }`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("arguments", 1, 32, 1, 41)},
			},
			{
				Code:     `interface I { [arguments?.length]: number }`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("arguments", 1, 16, 1, 25)},
			},
			{
				Code:     "/** @import { join } from 'node:path' */\nimport type { join } from 'node:path';\njoin?.('a', 'b');",
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("join", 3, 1, 3, 5)},
			},
			{
				Code:     "export {};\ndeclare global {\n\tconst keys: { readonly id: unique symbol };\n}\nkeys?.id;",
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("keys", 5, 1, 5, 5)},
			},
			{
				Code:     "export {};\ndeclare global {\n\tconst keys: { readonly id: unique symbol };\n}\ndeclare global {\n\tinterface Item { [keys?.id]: number; }\n}",
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("keys", 6, 20, 6, 24)},
			},
			{
				Code:     "export type keys = { id: 'id' };\ndeclare global { const keys: { id: 'id' }; }\ndeclare global { interface Item { [keys?.id]: number; } }",
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("keys", 3, 36, 3, 40)},
			},
			{
				Code:     "import type { keys } from './keys';\ndeclare global { const keys: { id: 'id' }; }\ndeclare global { interface Item { [keys?.id]: number; } }",
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("keys", 3, 36, 3, 40)},
			},
			{
				Code:     "export {};\ndeclare module \"foo\" { const keys: { id: 'id' }; }\ndeclare module \"foo\" { interface Item { [keys?.id]: number; } }",
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("keys", 3, 42, 3, 46)},
			},
			{
				Code:     "export {};\ndeclare global { namespace N { const keys: { id: 'id' }; } }\ndeclare global {\n\tnamespace N { interface Item { [keys?.id]: number; } }\n}",
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("keys", 4, 34, 4, 38)},
			},
			{
				Code:     "export {};\ndeclare global { namespace N { const keys: { id: 'id' }; } }\ndeclare global {\n\ttype keys = { id: 'id' };\n\tnamespace N { interface Item { [keys?.id]: number; } }\n}",
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("keys", 5, 34, 5, 38)},
			},
			{
				Code:     "export {};\ndeclare global {\n\tnamespace keys { export type T = number; }\n\tnamespace N { const keys: { id: 'id' }; }\n}\ndeclare global {\n\tnamespace N { interface Item { [keys?.id]: number; } }\n}",
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("keys", 7, 34, 7, 38)},
			},
			{
				Code:            `arguments?.[0];`,
				FileName:        "file.cts",
				LanguageOptions: rule.LanguageOptions{SourceType: "commonjs"},
				Errors:          []rule_tester.InvalidTestCaseError{undeclaredError("arguments", 1, 1, 1, 10)},
			},
			// CommonJS-synthesized exports/module symbols in module JS files and disabled .cjs globals
			{
				Code:     `exports.foo = 1; exports?.bar;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("exports", 1, 18, 1, 25)},
			},
			{
				Code:     `module.exports = {}; module?.exports;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("module", 1, 22, 1, 28)},
			},
			{
				Code:     `require("x"); exports?.bar;`,
				FileName: "file.mjs",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("exports", 1, 15, 1, 22)},
			},
			{
				Code:     `/* global exports: off */ exports.foo = 1; exports?.bar;`,
				FileName: "file.cjs",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("exports", 1, 44, 1, 51)},
			},
			{
				Code:     `/* global module: off */ module.exports = {}; module?.exports;`,
				FileName: "file.cjs",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("module", 1, 47, 1, 53)},
			},
			{
				Code:     "/** @typedef {{ bar?: number }} foo */\nexports.foo = 1;\nfoo?.bar;",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 3, 1, 3, 4)},
			},
			{
				Code:     "/** @typedef {{ bar?: number }} foo */\nObject.defineProperty(exports, \"foo\", { value: 1 });\nfoo?.bar;",
				FileName: "file.cjs",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 3, 1, 3, 4)},
			},
			// Export aliases merged with type-only declarations
			{
				Code:     `export type foo = { bar?: number }; export {foo}; foo?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 51, 1, 54)},
			},
			{
				Code:     `export interface foo { bar?: number } export {foo} from "./other"; foo?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 68, 1, 71)},
			},
			{
				Code:     `export interface foo { bar?: number } export * as foo from "./other"; foo?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 71, 1, 74)},
			},
			{
				Code:     `export default interface foo {} foo?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 33, 1, 36)},
			},
			{
				Code:     `import foo, {type bar} from "foo"; bar?.y;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("bar", 1, 36, 1, 39)},
			},
			{
				Code:     `namespace N { const foo = 1; } namespace N { foo?.bar; }`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 46, 1, 49)},
			},
			{
				Code:     `namespace N { export type foo = 1; } namespace N { foo?.bar; }`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 52, 1, 55)},
			},
			{
				Code:     `declare global { var foo: any; } global?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("global", 1, 34, 1, 40)},
			},
			{
				Code:     `class C { @(arguments?.[0]) method() {} }`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("arguments", 1, 13, 1, 22)},
			},
			{
				Code:     `/** @template foo */ function f() { foo?.bar; }`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 37, 1, 40)},
			},

			// Type-only declarations, imports, JSDoc, and augmentations
			{
				Code:     `import type foo from "foo"; foo?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 29, 1, 32)},
			},
			{
				Code:     `import type * as foo from "foo"; foo?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 34, 1, 37)},
			},
			{
				Code:     `import type foo = require("foo"); foo?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 35, 1, 38)},
			},
			{
				Code:     `function f<foo>() { foo?.bar; }`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 21, 1, 24)},
			},
			{
				Code:     `class C<foo> { m() { foo?.bar; } }`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 22, 1, 25)},
			},
			{
				Code:     `declare global { var foo: any; } foo?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 34, 1, 37)},
			},
			{
				Code:     `export {}; declare global { var foo: any; } foo?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 45, 1, 48)},
			},
			{
				Code:     `declare module "x" { const foo: any; } foo?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 40, 1, 43)},
			},
			{
				Code:     `namespace foo.bar { export const x = 1; } foo?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 43, 1, 46)},
			},
			{
				Code:     `export {foo} from "foo"; foo?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 26, 1, 29)},
			},
			{
				Code:     `export * as foo from "foo"; foo?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 29, 1, 32)},
			},
			{
				Code:     "/** @typedef {{ bar?: number }} foo */\nfoo?.bar;",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 2, 1, 2, 4)},
			},
			{
				Code:     "/** @import { foo } from \"./mod.js\" */\nfoo?.bar;",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 2, 1, 2, 4)},
			},

			// UTF-16 ranges, escapes, and multiline spans
			{
				Code:     `fo\u006f?.bar;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 9)},
			},
			{
				Code:     `/* 🚀 */ foo?.bar;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 10, 1, 13)},
			},
			{
				Code:     "foo\n  /* comment */\n  ?.bar;",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},

			// Documented differences from upstream (catching genuine ReferenceErrors)
			{
				Code:     `Record?.foo;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("Record", 1, 1, 1, 7)},
			},
			{
				Code:            `BigInt?.(1);`,
				FileName:        "file.ts",
				LanguageOptions: rule.LanguageOptions{ECMAVersion: 2019},
				Errors:          []rule_tester.InvalidTestCaseError{undeclaredError("BigInt", 1, 1, 1, 7)},
			},
			{
				Code:            `Temporal?.Now;`,
				FileName:        "file.ts",
				LanguageOptions: rule.LanguageOptions{ECMAVersion: 2020},
				Errors:          []rule_tester.InvalidTestCaseError{undeclaredError("Temporal", 1, 1, 1, 9)},
			},
			{
				Code:     `function f(a = foo?.bar) { const foo = {}; }`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 16, 1, 19)},
			},
			{
				Code:     `function f(a = foo?.bar) { var foo = {}; }`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 16, 1, 19)},
			},
			{
				Code:     `const C = @(foo?.dec) class foo {};`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 13, 1, 16)},
			},
			{
				Code:     `class C { method(@(foo?.dec) x: any, foo: any) {} }`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 20, 1, 23)},
			},
			{
				Code:     `class C { method(@(foo?.dec) x: any) { const foo = 1; } }`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 20, 1, 23)},
			},
			{
				Code:     `class C { constructor(@(foo?.dec) x: any, foo: any) {} }`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 25, 1, 28)},
			},
			{
				Code:     `class C { method(@(arguments?.[0]) x: any) {} }`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("arguments", 1, 20, 1, 29)},
			},
			{
				Code:     `class C { set x(@(arguments?.[0]) v: any) {} }`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("arguments", 1, 19, 1, 28)},
			},
		},
	)
}

func TestNoOptionalChainingOnUndeclaredVariableNilRefs(t *testing.T) {
	cases := []struct {
		name      string
		code      string
		wantName  string
		wantRange core.TextRange
	}{
		{name: "undeclared", code: `foo?.bar;`, wantName: "foo", wantRange: core.NewTextRange(0, 3)},
		{name: "declared", code: `let foo; foo?.bar;`, wantName: ""},
		{name: "global", code: `globalThis?.foo;`, wantName: ""},
		{name: "no-optional-chain", code: `foo.bar;`, wantName: ""},
		{name: "arguments-in-function", code: `function f() { arguments?.[0]; }`, wantName: ""},
		{name: "missing-base-recovery", code: `?.bar;`, wantName: ""},
		{name: "missing-member-recovery", code: `foo?.`, wantName: "foo", wantRange: core.NewTextRange(0, 3)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sf := parser.ParseSourceFile(
				ast.SourceFileParseOptions{
					FileName: tspath.RootedFilePath("/test.js"),
					PathKey:  tspath.PathKey("/test.js"),
				},
				tc.code,
				core.ScriptKindJS,
			)
			var diagnostics []rule.RuleDiagnostic
			ctx := rule.RuleContext{
				SourceFile: sf,
			}.WithReporter(
				no_optional_chaining_on_undeclared_variable.NoOptionalChainingOnUndeclaredVariableRule.Name,
				rule.SeverityError,
				func(d rule.RuleDiagnostic) {
					diagnostics = append(diagnostics, d)
				},
			)

			listeners := no_optional_chaining_on_undeclared_variable.NoOptionalChainingOnUndeclaredVariableRule.Run(ctx, nil)
			utils.VisitDescendants(sf.AsNode(), func(n *ast.Node) bool {
				if listener, ok := listeners[n.Kind]; ok {
					listener(n)
				}
				return true
			})

			if tc.wantName == "" {
				if len(diagnostics) != 0 {
					t.Fatalf("expected 0 diagnostics, got %d: %+v", len(diagnostics), diagnostics)
				}
				return
			}
			if len(diagnostics) != 1 {
				t.Fatalf("expected 1 diagnostic, got %d: %+v", len(diagnostics), diagnostics)
			}
			wantMsg := "Optional chaining on undeclared variable `" + tc.wantName + "` throws a ReferenceError."
			if diagnostics[0].Message.Id != messageID || diagnostics[0].Message.Description != wantMsg {
				t.Fatalf("got (%q, %q), want (%q, %q)", diagnostics[0].Message.Id, diagnostics[0].Message.Description, messageID, wantMsg)
			}
			if diagnostics[0].Message.Data["name"] != tc.wantName {
				t.Fatalf("got Data=%v, want name=%q", diagnostics[0].Message.Data, tc.wantName)
			}
			if diagnostics[0].Range != tc.wantRange {
				t.Fatalf("got Range=%v, want %v", diagnostics[0].Range, tc.wantRange)
			}
		})
	}
}
