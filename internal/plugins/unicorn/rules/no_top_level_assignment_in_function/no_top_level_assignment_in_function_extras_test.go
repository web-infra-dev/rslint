package no_top_level_assignment_in_function_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_top_level_assignment_in_function"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoTopLevelAssignmentInFunctionExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&no_top_level_assignment_in_function.NoTopLevelAssignmentInFunctionRule,
		[]rule_tester.ValidTestCase{
			// Empty files, pure type-only modules, anonymous/type-only default exports,
			// and barrel re-exports (early exit in Run).
			jsValid(""),
			jsValid("// comment only"),
			tsValid("export interface A {}\nexport type B = number;\n(() => {\n\tA = 1 as any;\n\tB = 1 as any;\n})();"),
			jsValid("export * from './m';\n(() => {\n\tcache = 1;\n})();"),
			jsValid("export { cache } from './m';\nexport * as ns from './m';\nfunction f() {\n\tcache = 1;\n\tns = 2;\n}"),
			jsValid("export default function() {\n\tx = 1;\n}"),
			tsValid("export default interface Foo {}\n(() => {\n\tFoo = 1 as any;\n})();"),

			// Non-top-level declarations (standalone and shadowing a same-named top-level
			// binding so isTopLevelDeclaration's false branches are actually exercised).
			jsValid("for (let i = 0; i < 1; i++) {\n\tfunction f() {\n\t\ti = 2;\n\t}\n}"),
			jsValid("let i;\nfor (let i = 0; i < 1; i++) {\n\tfunction f() {\n\t\ti = 2;\n\t}\n}"),
			jsValid("let x;\nfor (let x of items) {\n\tfunction f() {\n\t\tx = 1;\n\t}\n}"),
			jsValid("let x;\nfor (let x in obj) {\n\tfunction f() {\n\t\tx = 1;\n\t}\n}"),
			jsValid("let cache;\nfunction f() {\n\tlet cache;\n\tcache = 1;\n}"),
			jsValid("let error;\ntry {} catch (error) {\n\tfunction f() {\n\t\terror = null;\n\t}\n}"),
			jsValid("let error;\ntry {} catch ({ error }) {\n\tfunction f() {\n\t\terror = null;\n\t}\n}"),
			jsValid("let cache;\nswitch (a) {\n\tcase 1:\n\t\tlet cache;\n\t\tfunction f() {\n\t\t\tcache = 1;\n\t\t}\n}"),
			jsValid("let cache;\nif (enabled) {\n\tfunction cache() {}\n\tfunction f() {\n\t\tcache = 1;\n\t}\n}"),
			jsValid("if (enabled) {\n\tfunction cache() {}\n}\nfunction f() {\n\tcache = 1;\n}"),
			jsValid("let local;\nclass C {\n\tstatic {\n\t\tvar local = 0;\n\t\tfunction f() {\n\t\t\tlocal = 1;\n\t\t}\n\t}\n}"),
			tsValid("let x: any, y: any;\nnamespace N {\n\tvar x = 1;\n\tlet y = 2;\n\tfunction f() {\n\t\tx = 3;\n\t\ty = 4;\n\t}\n}"),
			tsValid("export {};\ndeclare global {\n\tvar x: number;\n}\nfunction f() {\n\tx = 1;\n\tglobal = 1 as any;\n}"),
			tsValid("declare module 'foo' {\n\tvar x: number;\n}\nfunction f() {\n\tx = 1;\n}"),

			// Shadowing inside functions, parameters, named function/class expressions,
			// implicit `arguments`, class declaration's own inner scope, block-scoped
			// require() in JS, and block-nested namespaces in TS.
			jsValid("let cache;\nfunction f() {\n\tcache = 1;\n\tvar cache;\n}"),
			jsValid("let cache;\nfunction f() {\n\tif (cond) {\n\t\tvar cache;\n\t}\n\tcache = 1;\n}"),
			jsValid("let cache;\nfunction f(cache, x = (cache = 1)) {}"),
			jsValid("let cache;\nfunction f(x = (cache = 1), cache) {}"),
			jsValid("let cache;\nconst f = function cache() {\n\tcache = 1;\n};"),
			jsValid("let Cache;\nconst C = class Cache {\n\tbuild() {\n\t\tCache = 1;\n\t}\n};"),
			tsValid("let Cache: any;\nfunction f() {\n\t@(() => {\n\t\tCache = 1;\n\t})\n\tclass Cache {}\n}"),
			jsValid("class Cache {\n\tbuild() {\n\t\tCache = 1;\n\t}\n}"),
			tsValid("class Cache {\n\t@(() => {\n\t\tCache = 1 as any;\n\t})\n\tm() {}\n}"),
			tsValid("class Cache {\n\tbuild() {\n\t\tCache = 1 as any;\n\t}\n}\nnamespace Cache {\n\texport const a = 1;\n}"),
			tsValid("class Cache extends (() => {\n\tCache = 1 as any;\n\treturn Object;\n})() {}"),
			tsValid("export default interface I {}\nexport default class Cache {\n\tbuild() {\n\t\tCache = 1 as any;\n\t\tI = 1 as any;\n\t}\n}"),
			tsValid("export default interface I {}\nexport default function foo() {}\nfunction bar(foo: any) {\n\tfoo = 1;\n\tI = 1 as any;\n}"),
			jsValid("let arguments;\nfunction f() {\n\targuments = [];\n}"),
			jsValid("let arguments;\nfunction f() {\n\tconst g = () => {\n\t\targuments = [];\n\t};\n}"),
			jsValid("let x = 1;\nif (cond) {\n\tconst x = require('foo');\n\tfunction f() {\n\t\tx = 2;\n\t}\n}"),
			jsValid("let cache = require('node:path');\nif (debug) {\n\tlet cache = require('node:os');\n\tfunction reset() {\n\t\tcache = null;\n\t}\n}"),
			jsValid("export {};\nlet cache = require('node:path');\nif (debug) {\n\tlet cache = require('node:os');\n\tfunction reset() {\n\t\tcache = null;\n\t}\n}"),
			jsValid("/** @typedef {number} N.Foo */\nif (cond) {\n\tconst N = require('n');\n\tfunction f() {\n\t\tN = 1;\n\t}\n}"),
			tsValid("let N: any = 1;\nif (cond) {\n\tnamespace N {\n\t\texport type T = number;\n\t}\n\tfunction f() {\n\t\tN = 2;\n\t}\n}"),
			jsValid("let index = 0;\nfunction build() {\n\treturn {\n\t\t[(() => {\n\t\t\tlet index = 1;\n\t\t\tindex++;\n\t\t})()]() {\n\t\t\tconst index = 10;\n\t\t\treturn index;\n\t\t},\n\t};\n}"),
			tsValid("namespace N {\n\texport const y = 2;\n}\nif (cond) {\n\tnamespace N {\n\t\texport const x = 1;\n\t}\n\tfunction f() {\n\t\tN = {} as any;\n\t}\n}"),
			tsValid("namespace N {\n\texport type T = number;\n}\nif (cond) {\n\tnamespace N {\n\t\texport const x = 1;\n\t}\n\tfunction f() {\n\t\tN = {} as any;\n\t}\n}"),
			tsValid("namespace N.Sub {\n\texport const a = 1;\n}\nif (cond) {\n\tnamespace N {\n\t\texport const b = 2;\n\t}\n\tfunction f() {\n\t\tN = {} as any;\n\t}\n}"),

			// Writes outside functions: computed keys, class/method/accessor decorators,
			// heritage clauses, class fields, auto-accessors, static blocks, top-level
			// destructuring/updates/loops, namespaces, and bodyless ambient declarations.
			jsValid("let cache;\nclass C {\n\t[(cache = 'm')]() {}\n\tget [(cache = 'g')]() {\n\t\treturn 1;\n\t}\n\tset [(cache = 's')](v) {}\n}"),
			jsValid("let cache;\nconst o = {\n\t[(cache = 'm')]() {},\n\tget [(cache = 'g')]() {\n\t\treturn 1;\n\t},\n\tset [(cache = 's')](v) {},\n};"),
			jsValid("let cache;\nclass C extends (cache = Base) {}"),
			tsValid("let cache: any;\n@(cache = dec)\nclass C {}"),
			tsValid("let cache: any;\nclass C {\n\t@(cache = dec)\n\tm() {}\n\t@(cache = dec)\n\tget g() {\n\t\treturn 1;\n\t}\n\t@(cache = dec)\n\tset s(v: any) {}\n}"),
			tsValid("let cache: any;\nclass C {\n\taccessor field = (cache = 1);\n\tstatic staticField = (cache = 2);\n}"),
			tsValid("let cache: any;\nnamespace N {\n\tcache = 1;\n}"),
			jsValid("let cache;\n[cache] = arr;\n({ cache } = obj);\nfor (cache of items) {}\nfor ([cache] of items) {}\nfor (cache in obj) {}\ncache++;\ncache += 1;"),
			tsValid("let cache: any;\ndeclare function g(x = (cache = 1)): void;"),

			// Property mutations, reads, destructuring default RHS, computed key reads,
			// and `delete` are not direct variable writes.
			jsValid("let cache = {};\nfunction f(o) {\n\tcache.a = 1;\n\tcache[0] = 1;\n\tcache.a++;\n\t({ a: cache.b } = o);\n\t[cache.b] = o;\n\tdelete cache.a;\n}"),
			jsValid("let cache;\nfunction f(o) {\n\tlet x;\n\t({ x = cache } = o);\n\t({ a: x = [cache] } = o);\n\t({ [cache]: x } = o);\n\tconst a = [...cache];\n\tconst b = { ...cache };\n\tconst c = { cache };\n}"),

			// Undeclared, configured globals, CommonJS wrapper exports, and JSDoc tags.
			jsValid("function f() {\n\tunknownVar = 1;\n\texports = {};\n\tconsole = {};\n}"),
			{
				Code:     "function f() {\n\tcache = 1;\n}",
				FileName: "file.js",
				Globals:  map[string]any{"cache": "writable"},
			},
			jsValid("exports.foo = 1;\nfunction f() {\n\tfoo = 2;\n}"),
			jsValid("/** @typedef {number} cache */\nfunction f() {\n\tcache = 1;\n}"),
			jsValid("/** @import { cache } from 'mod' */\nfunction f() {\n\tcache = 1;\n}"),

			// TypeScript forms matching upstream behavior (valid in both).
			tsValid("type Foo = number;\nfunction f() {\n\tFoo = 1;\n}"),
			tsValid("export {};\ninterface Foo {}\nfunction f() {\n\tFoo = 1;\n}"),
			tsValid("namespace A.B {\n\texport const x = 1;\n}\nfunction f() {\n\tA = {} as any;\n\tB = {} as any;\n}"),
			tsValid("let cache: any;\nfunction f() {\n\t(cache satisfies any) = 1;\n}"),

			// Documented differences from upstream (ignored in Rslint, reported in upstream).
			tsValid("interface Map<K, V> {}\nfunction f() {\n\tMap = 1;\n}"),
			tsValid("type Map = number;\nfunction f() {\n\tMap = 1 as any;\n}"),
			jsValid("let arguments;\nfunction f(x = (arguments = [])) {}"),
		},
		[]rule_tester.InvalidTestCase{
			// Compound, logical, and update operators.
			jsInvalid(
				"let count = 0;\nfunction f() {\n\tcount &&= 1;\n\t++count;\n\tcount--;\n}",
				makeError("count", 3, 2, 3, 7),
				makeError("count", 4, 4, 4, 9),
				makeError("count", 5, 2, 5, 7),
			),

			// Expression-body arrow function, IIFE, object methods/accessors, class constructor/accessors.
			jsInvalid(
				"let index = 0;\nconst next = () => index++;",
				makeError("index", 2, 20, 2, 25),
			),
			jsInvalid(
				"let cache;\n(() => {\n\tcache = 1;\n})();",
				makeError("cache", 3, 2, 3, 7),
			),
			jsInvalid(
				"let cache;\nconst o = {\n\tm() {\n\t\tcache = 1;\n\t},\n\tget g() {\n\t\tcache = 2;\n\t\treturn 1;\n\t},\n\tset s(v) {\n\t\tcache = v;\n\t},\n};",
				makeError("cache", 4, 3, 4, 8),
				makeError("cache", 7, 3, 7, 8),
				makeError("cache", 11, 3, 11, 8),
			),
			jsInvalid(
				"let cache;\nclass C {\n\tconstructor() {\n\t\tcache = 1;\n\t}\n\tget g() {\n\t\tcache = 2;\n\t\treturn 1;\n\t}\n\tset s(v) {\n\t\tcache = v;\n\t}\n}",
				makeError("cache", 4, 3, 4, 8),
				makeError("cache", 7, 3, 7, 8),
				makeError("cache", 11, 3, 11, 8),
			),

			// Nested class static block / field / computed key / method decorator inside a function,
			// and function inside a top-level class static block.
			jsInvalid(
				"let cache;\nfunction f() {\n\tclass C {\n\t\tstatic {\n\t\t\tcache = 1;\n\t\t}\n\t\tfield = (cache = 2);\n\t\t[(cache = 'm')]() {}\n\t}\n}",
				makeError("cache", 5, 4, 5, 9),
				makeError("cache", 7, 12, 7, 17),
				makeError("cache", 8, 5, 8, 10),
			),
			tsInvalid(
				"let cache: any;\nfunction f() {\n\tclass C {\n\t\t@(cache = dec)\n\t\tm() {}\n\t}\n}",
				makeError("cache", 4, 5, 4, 10),
			),
			jsInvalid(
				"let cache;\nclass C {\n\tstatic {\n\t\tconst f = () => {\n\t\t\tcache = 1;\n\t\t};\n\t}\n}",
				makeError("cache", 5, 4, 5, 9),
			),

			// Parameter defaults (including body shadowing and method defaults) and parameter decorators.
			jsInvalid(
				"let cache;\nfunction f(x = (cache = 1)) {\n\tlet cache;\n}",
				makeError("cache", 2, 17, 2, 22),
			),
			jsInvalid(
				"let cache;\nfunction f(x = (cache = 1)) {\n\tvar cache;\n}",
				makeError("cache", 2, 17, 2, 22),
			),
			jsInvalid(
				"let cache;\nclass C {\n\tm(x = (cache = 1)) {}\n}",
				makeError("cache", 3, 9, 3, 14),
			),
			tsInvalid(
				"let cache: any;\nclass C {\n\tm(@(cache = dec) cache: number) {}\n}",
				makeError("cache", 3, 6, 3, 11),
			),

			// Top-level `arguments` written inside arrow function.
			jsInvalid(
				"let arguments;\nconst f = () => {\n\targuments = [];\n};",
				makeError("arguments", 3, 2, 3, 11),
			),

			// Destructuring forms: defaults (reported once, not twice), rest, holes,
			// nested, parenthesized, for-in/for-of/for-await-of destructuring, chained writes.
			jsInvalid(
				"let cache;\nfunction f(o) {\n\t({ cache = 1 } = o);\n\t({ a: cache = 2 } = o);\n\t[cache = 3] = o;\n\t[, cache] = o;\n}",
				makeError("cache", 3, 5, 3, 10),
				makeError("cache", 4, 8, 4, 13),
				makeError("cache", 5, 3, 5, 8),
				makeError("cache", 6, 5, 6, 10),
			),
			jsInvalid(
				"let a, b;\nfunction f(o) {\n\t({ ...a } = o);\n\t[...b] = o;\n}",
				makeError("a", 3, 8, 3, 9),
				makeError("b", 4, 6, 4, 7),
			),
			jsInvalid(
				"let a, b, c;\nasync function f(items) {\n\tfor ([{ x: a = 1 }, ...b] of items) {}\n\tfor await ({ c } of items) {}\n}",
				makeError("a", 3, 13, 3, 14),
				makeError("b", 3, 25, 3, 26),
				makeError("c", 4, 15, 4, 16),
			),
			jsInvalid(
				"let a, b;\nfunction f(o) {\n\tfor ([a] in o) {}\n\tfor ({ length: b } in o) {}\n}",
				makeError("a", 3, 8, 3, 9),
				makeError("b", 4, 17, 4, 18),
			),
			jsInvalid(
				"let a, b;\nfunction f(o) {\n\t((a)) = 1;\n\t({ a = (b = 2) } = o);\n}",
				makeError("a", 3, 4, 3, 5),
				makeError("a", 4, 5, 4, 6),
				makeError("b", 4, 10, 4, 11),
			),

			// Exact source-order reporting across computed keys, default RHS writes,
			// nested destructuring inside defaults, and element-access indices.
			jsInvalid(
				"let a, b, c;\nfunction f(o) {\n\t({ [a = 'k']: b } = o);\n\t({ a = (b = 1), c } = o);\n\t[a = (b = 1), c] = o;\n\t[obj[a = 0], b] = o;\n\tfor ({ [a = 'k']: b } of o) {}\n\t({ a = ([b] = o), c } = o);\n\t({ x: [a] = [] } = o);\n}",
				makeError("a", 3, 6, 3, 7),
				makeError("b", 3, 16, 3, 17),
				makeError("a", 4, 5, 4, 6),
				makeError("b", 4, 10, 4, 11),
				makeError("c", 4, 18, 4, 19),
				makeError("a", 5, 3, 5, 4),
				makeError("b", 5, 8, 5, 9),
				makeError("c", 5, 16, 5, 17),
				makeError("a", 6, 7, 6, 8),
				makeError("b", 6, 15, 6, 16),
				makeError("a", 7, 10, 7, 11),
				makeError("b", 7, 20, 7, 21),
				makeError("a", 8, 5, 8, 6),
				makeError("b", 8, 11, 8, 12),
				makeError("c", 8, 20, 8, 21),
				makeError("a", 9, 9, 9, 10),
			),

			// Wrapped destructuring defaults (JSDoc casts, TS assertions, outer parens)
			// must each report exactly once.
			jsInvalid(
				"let a;\nfunction f(o) {\n\t({\n\t\t/** @satisfies {any} */\n\t\tp: a = 1,\n\t} = o);\n\t({\n\t\t/** @satisfies {any} */\n\t\tp: [a = 1],\n\t} = o);\n}",
				makeError("a", 5, 6, 5, 7),
				makeError("a", 9, 7, 9, 8),
			),
			tsInvalid(
				"let a: any;\nfunction f(o: any) {\n\t[([a = 1] as any)] = o;\n\t({ p: ([a = 1] as any) = [] } = o);\n\t({ p: (a = 1) as any } = o);\n\t[a = 1]! = o;\n\t([a = 1] as any) = o;\n\tfor ([a = 1]! of o) {}\n\tfor (([a = 1] as any) of o) {}\n}",
				makeError("a", 3, 5, 3, 6),
				makeError("a", 4, 10, 4, 11),
				makeError("a", 5, 9, 5, 10),
				makeError("a", 6, 3, 6, 4),
				makeError("a", 7, 4, 7, 5),
				makeError("a", 8, 8, 8, 9),
				makeError("a", 9, 9, 9, 10),
			),

			// All top-level declaration kinds: const, destructured decl, hoisted var,
			// non-block function, class (outside its own scope and in class decorator),
			// export default function/class (including standalone & interface-merged),
			// named/re-exported/namespace/export-import/export= bindings, CJS, JSDoc cast.
			jsInvalid(
				"const cache = 1;\nfunction f() {\n\tcache = 2;\n}",
				makeError("cache", 3, 2, 3, 7),
			),
			jsInvalid(
				"let { a, b: [c] } = source;\nfunction f() {\n\ta = 1;\n\tc = 2;\n}",
				makeError("a", 3, 2, 3, 3),
				makeError("c", 4, 2, 4, 3),
			),
			jsInvalid(
				"function f() {\n\ti = 0;\n\tk = 'a';\n\tx = 1;\n\ty = 2;\n\tz = 3;\n}\nfor (var i = 0; i < 1; i++) {}\nfor (var k in obj) {}\nfor (var x of items) {}\ntry {} catch (e) {\n\tvar y = 0;\n}\nswitch (a) {\n\tcase 1:\n\t\tvar z = 0;\n}",
				makeError("i", 2, 2, 2, 3),
				makeError("k", 3, 2, 3, 3),
				makeError("x", 4, 2, 4, 3),
				makeError("y", 5, 2, 5, 3),
				makeError("z", 6, 2, 6, 3),
			),
			jsInvalid(
				"if (enabled) function cache() {}\nfunction f() {\n\tcache = 1;\n}",
				makeError("cache", 3, 2, 3, 7),
			),
			jsInvalid(
				"class Cache {}\nfunction f() {\n\tCache = null;\n}",
				makeError("Cache", 3, 2, 3, 7),
			),
			tsInvalid(
				"class Cache {}\nnamespace Cache {\n\texport const a = 1;\n\texport function f() {\n\t\tCache = 1 as any;\n\t}\n}",
				makeError("Cache", 5, 3, 5, 8),
			),
			tsInvalid(
				"@(() => {\n\tCache = null as any;\n})\nclass Cache {}",
				makeError("Cache", 2, 2, 2, 7),
			),
			tsInvalid(
				"let Cache: any;\nconst C = @(() => {\n\tCache = 1;\n})\nclass Cache {};",
				makeError("Cache", 3, 2, 3, 7),
			),
			jsInvalid(
				"export default function cache() {\n\tcache = 1;\n}",
				makeError("cache", 2, 2, 2, 7),
			),
			tsInvalid(
				"@(() => {\n\tCache = 1 as any;\n})\nexport default class Cache {}",
				makeError("Cache", 2, 2, 2, 7),
			),
			jsInvalid(
				"export default function cache() {}\nfunction f() {\n\tcache = 1;\n}",
				makeError("cache", 3, 2, 3, 7),
			),
			jsInvalid(
				"export default class Cache {}\nfunction f() {\n\tCache = 1;\n}",
				makeError("Cache", 3, 2, 3, 7),
			),
			tsInvalid(
				"export default interface I {}\nexport default function foo() {}\nfunction bar() {\n\tI = 1 as any;\n\tfoo = 1 as any;\n}",
				makeError("foo", 5, 2, 5, 5),
			),
			tsInvalid(
				"export default interface I {}\nexport default class Foo {}\nfunction bar() {\n\tI = 1 as any;\n\tFoo = 1 as any;\n}",
				makeError("Foo", 5, 2, 5, 5),
			),
			jsInvalid(
				"export let cache = 0;\nfunction f() {\n\tcache = 1;\n}",
				makeError("cache", 3, 2, 3, 7),
			),
			jsInvalid(
				"let cache = 1;\nexport { cache as alias };\nfunction f() {\n\tcache = 2;\n\talias = 3;\n}",
				makeError("cache", 4, 2, 4, 7),
			),
			tsInvalid(
				"let cache = 1;\nexport = cache;\nfunction f() {\n\tcache = 2;\n}",
				makeError("cache", 4, 2, 4, 7),
			),
			tsInvalid(
				"export import eq = require('m');\nfunction f() {\n\teq = 1 as any;\n}",
				makeError("eq", 3, 2, 3, 4),
			),
			tsInvalid(
				"let A: any;\nnamespace Outer {\n\texport namespace A.B {\n\t\texport const x = 1;\n\t}\n\tfunction f() {\n\t\tA = 1;\n\t}\n}",
				makeError("A", 7, 3, 7, 4),
			),
			jsInvalid(
				"import { foo as a } from 'm';\nimport * as b from 'm';\nfunction f() {\n\ta = 1;\n\tb = 2;\n}",
				makeError("a", 4, 2, 4, 3),
				makeError("b", 5, 2, 5, 3),
			),
			jsInvalid(
				"if (cond) {\n\t/** @import { x } from 'other' */\n}\nimport { x } from 'real';\nfunction f() {\n\tx = 1;\n}",
				makeError("x", 6, 2, 6, 3),
			),
			jsInvalid(
				"let x = 1;\nif (cond) {\n\tconst x = require('foo');\n}\nfunction f() {\n\tx = 2;\n}",
				makeError("x", 6, 2, 6, 3),
			),
			jsInvalid(
				"let cache;\nfunction load(local, value) {\n\tif (local) {\n\t\tconst cache = require('node:path');\n\t\treturn cache.sep;\n\t}\n\tcache = value;\n}",
				makeError("cache", 7, 2, 7, 7),
			),
			jsInvalid(
				"let index = 0;\nfunction build() {\n\treturn {\n\t\t[index++]() {\n\t\t\tconst index = 10;\n\t\t\treturn index;\n\t\t},\n\t};\n}",
				makeError("index", 4, 4, 4, 9),
			),
			jsInvalid(
				"let index = 0;\nfunction build() {\n\tclass C {\n\t\t[index++]() {\n\t\t\tconst index = 10;\n\t\t\treturn index;\n\t\t}\n\t\tget [++index]() {\n\t\t\tconst index = 10;\n\t\t\treturn index;\n\t\t}\n\t}\n}",
				makeError("index", 4, 4, 4, 9),
				makeError("index", 8, 10, 8, 15),
			),
			tsInvalid(
				"namespace N {\n\texport type T = number;\n}\ndeclare namespace M {\n\ttype T = number;\n}\nfunction f() {\n\tN = {} as any;\n\tM = {} as any;\n}",
				makeError("N", 8, 2, 8, 3),
				makeError("M", 9, 2, 9, 3),
			),
			jsInvalid(
				"let cache;\nmodule.exports = function build() {\n\tcache = new Map();\n};",
				makeError("cache", 3, 2, 3, 7),
			),
			jsInvalid(
				"/* global cache:writable */\nlet cache;\nfunction f() {\n\tcache = 1;\n}",
				makeError("cache", 4, 2, 4, 7),
			),
			jsInvalid(
				"let cache;\nfunction f(o) {\n\twith (o) {\n\t\tcache = 1;\n\t}\n}",
				makeError("cache", 4, 3, 4, 8),
			),
			jsInvalid(
				"let cache;\nfunction f() {\n\t/** @type {any} */ (cache) = 1;\n\t/** @satisfies {any} */ (cache) = 2;\n}",
				makeError("cache", 3, 22, 3, 27),
				makeError("cache", 4, 27, 4, 32),
			),
			tsInvalid(
				"let cache: any;\nnamespace N {\n\tfunction f() {\n\t\tcache = 1;\n\t}\n}",
				makeError("cache", 4, 3, 4, 8),
			),
			tsInvalid(
				"let cache: any;\nclass C {\n\taccessor field = () => {\n\t\tcache = 1;\n\t};\n}",
				makeError("cache", 4, 3, 4, 8),
			),

			// TypeScript declarations & assertion-wrapped assignment targets
			// (including for-in/for-of with a same-named top-level variable T).
			tsInvalid(
				"enum E { A }\nconst enum CE { A }\nnamespace N { export const a = 1; }\ndeclare let d: number;\nimport eq = require('m');\nexport {};\nusing u = get();\nfunction f() {\n\tE = {} as any;\n\tCE = {} as any;\n\tN = {} as any;\n\td = 1;\n\teq = 1 as any;\n\tu = 1 as any;\n}",
				makeError("E", 9, 2, 9, 3),
				makeError("CE", 10, 2, 10, 4),
				makeError("N", 11, 2, 11, 3),
				makeError("d", 12, 2, 12, 3),
				makeError("eq", 13, 2, 13, 4),
				makeError("u", 14, 2, 14, 3),
			),
			tsInvalid(
				"let cache: any;\nlet T: any;\nfunction f(o: any) {\n\t(cache as number) = 1;\n\tcache! = 2;\n\t(<number>cache) = 3;\n\t[cache as T] = o;\n\t({ a: cache as number } = o);\n\t({ a: cache! } = o);\n\tfor ((cache as T) of o) {}\n\tfor ((cache as T) in o) {}\n}",
				makeError("cache", 4, 3, 4, 8),
				makeError("cache", 5, 2, 5, 7),
				makeError("cache", 6, 11, 6, 16),
				makeError("cache", 7, 3, 7, 8),
				makeError("cache", 8, 8, 8, 13),
				makeError("cache", 9, 8, 9, 13),
				makeError("cache", 10, 8, 10, 13),
				makeError("cache", 11, 8, 11, 13),
			),
			tsInvalid(
				"type Foo = number;\nlet Foo = 1;\nfunction f() {\n\tFoo = 2;\n}",
				makeError("Foo", 4, 2, 4, 5),
			),
			tsInvalid(
				"import type Foo from 'foo';\nfunction f() {\n\tFoo = 1 as any;\n}",
				makeError("Foo", 3, 2, 3, 5),
			),
		},
	)
}

func TestNoTopLevelAssignmentInFunctionNilGuards(t *testing.T) {
	if listeners := no_top_level_assignment_in_function.NoTopLevelAssignmentInFunctionRule.Run(rule.RuleContext{}, nil); listeners != nil {
		t.Fatalf("expected nil listeners when SourceFile is nil, got %v", listeners)
	}
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePath("/empty.js"),
		PathKey:  tspath.PathKey("/empty.js"),
	}, "", core.ScriptKindJS)
	if listeners := no_top_level_assignment_in_function.NoTopLevelAssignmentInFunctionRule.Run(rule.RuleContext{SourceFile: sf}, nil); listeners != nil {
		t.Fatalf("expected nil listeners when SourceFile has no statements, got %v", listeners)
	}
}
