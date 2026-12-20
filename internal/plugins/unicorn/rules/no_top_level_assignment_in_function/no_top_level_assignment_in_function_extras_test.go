package no_top_level_assignment_in_function_test

import (
	"testing"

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
			// Empty file / no statements.
			jsValid(""),
			jsValid("// comment only"),

			// Non-top-level declarations (block, loop, catch, switch, namespace).
			jsValid("for (let i = 0; i < 1; i++) {\n\tfunction f() {\n\t\ti = 2;\n\t}\n}"),
			jsValid("for (let x of items) {\n\tfunction f() {\n\t\tx = 1;\n\t}\n}"),
			jsValid("try {} catch (error) {\n\tfunction f() {\n\t\terror = null;\n\t}\n}"),
			jsValid("try {} catch ({ error }) {\n\tfunction f() {\n\t\terror = null;\n\t}\n}"),
			jsValid("switch (a) {\n\tcase 1:\n\t\tlet cache;\n\t\tfunction f() {\n\t\t\tcache = 1;\n\t\t}\n}"),
			jsValid("if (enabled) {\n\tfunction cache() {}\n\tfunction f() {\n\t\tcache = 1;\n\t}\n}"),
			jsValid("if (enabled) {\n\tfunction cache() {}\n}\nfunction f() {\n\tcache = 1;\n}"),
			tsValid("namespace N {\n\tvar x = 1;\n\tlet y = 2;\n\tfunction f() {\n\t\tx = 3;\n\t\ty = 4;\n\t}\n}"),
			tsValid("export {};\ndeclare global {\n\tvar x: number;\n}\nfunction f() {\n\tx = 1;\n}"),
			tsValid("declare module 'foo' {\n\tvar x: number;\n\tfunction f() {\n\t\tx = 1;\n\t}\n}"),

			// Shadowing inside functions, parameters, named function/class expressions,
			// implicit `arguments`, and class declaration's own inner scope.
			jsValid("let cache;\nfunction f() {\n\tcache = 1;\n\tvar cache;\n}"),
			jsValid("let cache;\nfunction f() {\n\tif (cond) {\n\t\tvar cache;\n\t}\n\tcache = 1;\n}"),
			jsValid("let cache;\nfunction f(cache, x = (cache = 1)) {}"),
			jsValid("let cache;\nfunction f(x = (cache = 1), cache) {}"),
			jsValid("let cache;\nconst f = function cache() {\n\tcache = 1;\n};"),
			jsValid("let Cache;\nconst C = class Cache {\n\tbuild() {\n\t\tCache = 1;\n\t}\n};"),
			jsValid("class Cache {\n\tbuild() {\n\t\tCache = 1;\n\t}\n}"),
			tsValid("class Cache {\n\tbuild() {\n\t\tCache = 1 as any;\n\t}\n}\nnamespace Cache {\n\texport const a = 1;\n}"),
			tsValid("class Cache extends (() => {\n\tCache = 1 as any;\n\treturn Object;\n})() {}"),
			jsValid("class C {\n\tstatic {\n\t\tvar local = 0;\n\t\tfunction f() {\n\t\t\tlocal = 1;\n\t\t}\n\t}\n}"),
			tsValid("let cache: any;\nnamespace N {\n\tcache = 1;\n}"),
			tsValid("let cache: any;\nclass C {\n\taccessor field = (cache = 1);\n\tstatic staticField = (cache = 2);\n}"),
			jsValid("let arguments;\nfunction f() {\n\targuments = [];\n}"),
			jsValid("let arguments;\nfunction f() {\n\tconst g = () => {\n\t\targuments = [];\n\t};\n}"),

			// Writes outside functions: computed keys, class/method decorators,
			// heritage clauses, class fields, static blocks, top-level loops.
			jsValid("let cache;\nclass C {\n\t[(cache = 'm')]() {}\n\tget [(cache = 'g')]() {\n\t\treturn 1;\n\t}\n\tset [(cache = 's')](v) {}\n}"),
			jsValid("let cache;\nconst o = {\n\t[(cache = 'm')]() {},\n\tget [(cache = 'g')]() {\n\t\treturn 1;\n\t},\n\tset [(cache = 's')](v) {},\n};"),
			jsValid("let cache;\nclass C extends (cache = Base) {}"),
			tsValid("let cache: any;\n@(cache = dec)\nclass C {}"),
			tsValid("let cache: any;\nclass C {\n\t@(cache = dec)\n\tm() {}\n}"),
			jsValid("let cache;\nfor (cache of items) {}"),
			jsValid("let cache;\nfor (cache in obj) {}"),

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

			// Type-only TypeScript declarations (differences documented in rule docs).
			tsValid("type Foo = number;\nfunction f() {\n\tFoo = 1;\n}"),
			tsValid("export {};\ninterface Foo {}\nfunction f() {\n\tFoo = 1;\n}"),
			tsValid("interface Map<K, V> {}\nfunction f() {\n\tMap = 1;\n}"),
			tsValid("namespace N {\n\texport type T = number;\n}\nfunction f() {\n\tN = {} as any;\n}"),
			tsValid("namespace A.B {\n\texport const x = 1;\n}\nfunction f() {\n\tA = {} as any;\n\tB = {} as any;\n}"),
			tsValid("let cache: any;\nfunction f() {\n\t(cache satisfies any) = 1;\n}"),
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

			// Nested class static block / field / computed key inside a function,
			// and function inside a top-level class static block.
			jsInvalid(
				"let cache;\nfunction f() {\n\tclass C {\n\t\tstatic {\n\t\t\tcache = 1;\n\t\t}\n\t\tfield = (cache = 2);\n\t\t[(cache = 'm')]() {}\n\t}\n}",
				makeError("cache", 5, 4, 5, 9),
				makeError("cache", 7, 12, 7, 17),
				makeError("cache", 8, 5, 8, 10),
			),
			jsInvalid(
				"let cache;\nclass C {\n\tstatic {\n\t\tconst f = () => {\n\t\t\tcache = 1;\n\t\t};\n\t}\n}",
				makeError("cache", 5, 4, 5, 9),
			),

			// Parameter defaults (including body shadowing that does not hide top-level binding)
			// and parameter decorators.
			jsInvalid(
				"let cache;\nfunction f(x = (cache = 1)) {\n\tlet cache;\n}",
				makeError("cache", 2, 17, 2, 22),
			),
			jsInvalid(
				"let cache;\nfunction f(x = (cache = 1)) {\n\tvar cache;\n}",
				makeError("cache", 2, 17, 2, 22),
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

			// Destructuring forms: defaults (reported once, not twice), rest, nested,
			// renamed, parenthesized, for-in/for-of/for-await-of destructuring, chained writes.
			jsInvalid(
				"let cache;\nfunction f(o) {\n\t({ cache = 1 } = o);\n\t({ a: cache = 2 } = o);\n\t[cache = 3] = o;\n}",
				makeError("cache", 3, 5, 3, 10),
				makeError("cache", 4, 8, 4, 13),
				makeError("cache", 5, 3, 5, 8),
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
				"let a, b;\nfunction f(o) {\n\t((a)) = 1;\n\t({ a = (b = 2) } = o);\n}",
				makeError("a", 3, 4, 3, 5),
				makeError("a", 4, 5, 4, 6),
				makeError("b", 4, 10, 4, 11),
			),

			// All top-level declaration kinds: const, destructured decl, hoisted var,
			// non-block function, class (outside its own scope and in class decorator),
			// export default function/class, named/namespace imports, CJS file, global comment + decl.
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
				"function f() {\n\tx = 1;\n\ty = 2;\n\tz = 3;\n}\nfor (var x of items) {}\ntry {} catch (e) {\n\tvar y = 0;\n}\nswitch (a) {\n\tcase 1:\n\t\tvar z = 0;\n}",
				makeError("x", 2, 2, 2, 3),
				makeError("y", 3, 2, 3, 3),
				makeError("z", 4, 2, 4, 3),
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
				"@(() => {\n\tCache = null as any;\n})\nclass Cache {}",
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
			jsInvalid(
				"export let cache = 0;\nfunction f() {\n\tcache = 1;\n}",
				makeError("cache", 3, 2, 3, 7),
			),
			jsInvalid(
				"import { foo as a } from 'm';\nimport * as b from 'm';\nfunction f() {\n\ta = 1;\n\tb = 2;\n}",
				makeError("a", 4, 2, 4, 3),
				makeError("b", 5, 2, 5, 3),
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
			jsInvalid(
				"let a, b;\nfunction f(o) {\n\t[a = (b = 1)] = o;\n\t({ x: [a] = [] } = o);\n}",
				makeError("a", 3, 3, 3, 4),
				makeError("b", 3, 8, 3, 9),
				makeError("a", 4, 9, 4, 10),
			),
			jsInvalid(
				"let a;\nfunction f(o) {\n\tlet local;\n\t({ [a = 'k']: local } = o);\n}",
				makeError("a", 4, 6, 4, 7),
			),

			// TypeScript declarations & assertion-wrapped assignment targets.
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
				"let cache: any;\nlet T: any;\nfunction f(o: any) {\n\t(cache as number) = 1;\n\tcache! = 2;\n\t(<number>cache) = 3;\n\t[cache as T] = o;\n\t({ a: cache as number } = o);\n\t({ a: cache! } = o);\n\tfor (cache! of o) {}\n}",
				makeError("cache", 4, 3, 4, 8),
				makeError("cache", 5, 2, 5, 7),
				makeError("cache", 6, 11, 6, 16),
				makeError("cache", 7, 3, 7, 8),
				makeError("cache", 8, 8, 8, 13),
				makeError("cache", 9, 8, 9, 13),
				makeError("cache", 10, 7, 10, 12),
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
		t.Fatalf("expected nil listeners when SourceFile and Refs are nil, got %v", listeners)
	}
}
