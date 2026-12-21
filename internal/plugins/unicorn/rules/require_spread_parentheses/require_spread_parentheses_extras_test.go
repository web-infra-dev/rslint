package require_spread_parentheses_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/require_spread_parentheses"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"gotest.tools/v3/assert"
)

func TestRequireSpreadParenthesesExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &require_spread_parentheses.RequireSpreadParenthesesRule,
		[]rule_tester.ValidTestCase{
			// Non-checked expression kinds.
			{Code: "fn(...source!);", FileName: "example.ts"},
			{Code: "fn(...(first + second)!);", FileName: "example.ts"},
			{Code: "fn(...generic<string>);", FileName: "example.ts"},
			{Code: "fn(...typeof value);", FileName: "example.js"},
			{Code: "fn(...!value);", FileName: "example.js"},
			{Code: "fn(...void value);", FileName: "example.js"},
			{Code: "fn(...++count);", FileName: "example.js"},
			{Code: "fn(...new Set(items));", FileName: "example.js"},
			{Code: "fn(...tag`template`);", FileName: "example.js"},
			{Code: "fn(...() => []);", FileName: "example.js"},
			{Code: "fn(...function() {});", FileName: "example.js"},
			{Code: "fn(...class {});", FileName: "example.js"},
			{Code: "fn(...[first + second]);", FileName: "example.js"},

			// Non-async `await(...)` and script-mode `await(...)` are call expressions, not AwaitExpressions.
			{Code: "function f() { return fn(...await (load())); }", FileName: "example.js"},
			{
				Code:            "fn(...await (load()));",
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},

			// Top-level `await` followed by a regular expression in module mode (no import/export):
			// `/id(...foo|bar)/g` is a regex literal, not division around a spread call.
			{
				Code:            `console.log(await /id(...foo|bar)/g.test("id` + `bar"));`,
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			{
				Code:            `console.log(await/id(...foo|bar)/g.test("id` + `bar"));`,
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			{
				Code:            `console.log(...(await /a,b/g.exec("a,b")));`,
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			{
				Code:            `<Component {...await /a|b/g.exec("a")} />;`,
				FileName:        "example.jsx",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			// Top-level `await /regex/` inside object/class computed keys in ES modules
			// (with or without `export {}`, and in `.mjs`): regexes that resemble spreads
			// must produce zero diagnostics and never be rewritten.
			{
				Code:            `const table = { [await /id(...foo|bar)/g.test("id` + `bar")]: 1 };`,
				FileName:        "sample.mjs",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			{
				Code:            `export {}; const table = { [await /id(...foo|bar)/g.test("id` + `bar")]: 1 };`,
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			{
				Code:            `const table = { [await /id(...foo|bar)/g.test("id` + `bar")]: 1 };`,
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			{
				Code:            `class C { [await /id(...foo|bar)/g.test("id` + `bar")] = 1; static [await /id(...foo|bar)/g.test("id` + `bar")]() {} }`,
				FileName:        "sample.mjs",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			{
				Code:            `const table = { [await /a]: 1, [[fn(...b + c)]/g]: 2 };`,
				FileName:        "sample.mjs",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			{
				Code:            `const a = { [await /x]: 1 }; fn(...b + c); const z = { [[y]/g]: 2 };`,
				FileName:        "sample.mjs",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			// Top-level `await /regex/` inside method, constructor, and setter parameter
			// decorators in ES modules: regexes resembling spreads must not be rewritten.
			{
				Code:            "class C {\n  run(@tag({ [String(await /id(...foo|bar)/g.test(\"id" + "bar\"))]: 1 }) n: number) {}\n}\nexport {};",
				FileName:        "example.ts",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			{
				Code:            "class C {\n  constructor(@tag({ [String(await /id(...foo|bar)/g.test(\"id" + "bar\"))]: 1 }) n: number) {}\n  set value(@tag({ [String(await /id(...foo|bar)/g.test(\"id" + "bar\"))]: 1 }) v: number) {}\n}\nexport {};",
				FileName:        "example.ts",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			// Class static blocks alongside top-level `await` must not crash and keep static-block semantics.
			{
				Code:            "class Cache {\n  static { this.items = []; }\n}\nawait Promise.resolve();",
				FileName:        "sample.mjs",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			{
				Code:            "class Cache {\n  static { this.items = []; }\n}\nawait Promise.resolve();",
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			// Invalid ESM syntax using bare/divided `await` produces no diagnostics or bogus edits in module mode.
			{
				Code:            "const obj = { ...await };",
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			{
				Code:            "const r = await / 2;\nfn(...a + b);",
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			// Destructuring rest targets remain ignored in reparsed module/commonjs ASTs.
			{
				Code:            "await init();\n[...a as any] = arr;",
				FileName:        "example.ts",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
			{
				Code:            "const await = 2;\n[...a as any] = arr;",
				FileName:        "sample.cts",
				LanguageOptions: rule.LanguageOptions{SourceType: "commonjs"},
			},

			// JSX spread attributes skip await/yield; JSX spread children are not checked.
			{Code: "<Component {...await (a || b)} />;", FileName: "example.jsx"},
			{Code: "function* render() { return <Component {...yield a || b} />; }", FileName: "example.jsx"},
			{Code: "function* render() { return <Component {...yield* props} />; }", FileName: "example.jsx"},
			{Code: "function* render() { return <Component {...yield} />; }", FileName: "example.jsx"},
			{Code: "<div>{...a && b}</div>;", FileName: "example.jsx"},

			// JavaScript JSDoc @type / @satisfies casts already have surrounding parentheses.
			{Code: "fn(.../** @type {string[]} */ (first + second));", FileName: "example.js"},
			{Code: "fn(.../** @type {string[]} */ (source));", FileName: "example.js"},
			{Code: "fn(.../** @satisfies {string[]} */ (first + second));", FileName: "example.js"},
			{Code: "const obj = { /** @type {any} */ ...source };", FileName: "example.js"},

			// Destructuring assignment rest targets (RestElement in ESTree, SpreadElement/SpreadAssignment in tsgo).
			{Code: "const {...rest} = obj;", FileName: "example.js"},
			{Code: "function f(...rest: number[]) {}", FileName: "example.ts"},
			{Code: "type T = [...U];", FileName: "example.ts"},
			{Code: "[...a as any] = arr;", FileName: "example.ts"},
			{Code: "({...a as any} = obj);", FileName: "example.ts"},
			{Code: "for ([...a as any] of arr) {}", FileName: "example.ts"},
			{Code: "for ({...a as any} of arr) {}", FileName: "example.ts"},
			{Code: "for ([...a as any] in obj) {}", FileName: "example.ts"},
			{Code: "[...<any>a] = arr;", FileName: "example.ts"},
			{Code: "[...a satisfies any] = arr;", FileName: "example.ts"},
			{Code: "({ x: [...a as any] } = obj);", FileName: "example.ts"},
			{Code: "[{ ...a as any }] = arr;", FileName: "example.ts"},
			{Code: "({ x: { ...a as any } = fallback } = obj);", FileName: "example.ts"},
		},
		[]rule_tester.InvalidTestCase{
			// Default values and computed keys inside destructuring are still runtime spreads.
			{
				Code:     "[a = [...x && y]] = arr;",
				FileName: "example.js",
				Output:   []string{"[a = [...(x && y)]] = arr;"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 10, 1, 16)},
			},
			{
				Code:     "({ a = [...x && y] } = obj);",
				FileName: "example.js",
				Output:   []string{"({ a = [...(x && y)] } = obj);"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 12, 1, 18)},
			},
			{
				Code:     "({ a: b = [...x && y] } = obj);",
				FileName: "example.js",
				Output:   []string{"({ a: b = [...(x && y)] } = obj);"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 15, 1, 21)},
			},
			{
				Code:     "({ [[...x && y]]: target } = obj);",
				FileName: "example.js",
				Output:   []string{"({ [[...(x && y)]]: target } = obj);"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 9, 1, 15)},
			},
			{
				Code:     "({ ...a as any } = { ...b && c });",
				FileName: "example.ts",
				Output:   []string{"({ ...a as any } = { ...(b && c) });"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 25, 1, 31)},
			},
			{
				Code:     "for (const item of [...a && b]) {}",
				FileName: "example.js",
				Output:   []string{"for (const item of [...(a && b)]) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 24, 1, 30)},
			},
			{
				Code:     "([...a && b]).foo = 1;",
				FileName: "example.js",
				Output:   []string{"([...(a && b)]).foo = 1;"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 6, 1, 12)},
			},
			// Runtime object spreads (SpreadAssignment) inside destructuring/assignments.
			{
				Code:     "({ a = { ...x && y } } = obj);",
				FileName: "example.js",
				Output:   []string{"({ a = { ...(x && y) } } = obj);"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 13, 1, 19)},
			},
			{
				Code:     "({ [{ ...x && y }]: target } = obj);",
				FileName: "example.js",
				Output:   []string{"({ [{ ...(x && y) }]: target } = obj);"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 10, 1, 16)},
			},
			{
				Code:     "const { a = { ...x && y } } = obj;",
				FileName: "example.js",
				Output:   []string{"const { a = { ...(x && y) } } = obj;"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 18, 1, 24)},
			},
			{
				Code:     "({...a && b}).foo = 1;",
				FileName: "example.js",
				Output:   []string{"({...(a && b)}).foo = 1;"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 6, 1, 12)},
			},
			// Spread inside `super(...)` call.
			{
				Code:     "class Sub extends Base { constructor() { super(...a && b); } }",
				FileName: "example.js",
				Output:   []string{"class Sub extends Base { constructor() { super(...(a && b)); } }"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 51, 1, 57)},
			},

			// Inner parentheses do not wrap the outermost expression.
			{
				Code:     "fn(...(first) as string[]);",
				FileName: "example.ts",
				Output:   []string{"fn(...((first) as string[]));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 7, 1, 26)},
			},
			{
				Code:     "fn(...(first) satisfies string[]);",
				FileName: "example.ts",
				Output:   []string{"fn(...((first) satisfies string[]));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 7, 1, 33)},
			},
			{
				Code:     "fn(...<string[]>(source));",
				FileName: "example.ts",
				Output:   []string{"fn(...(<string[]>(source)));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 7, 1, 25)},
			},
			{
				Code:     "async function f() { fn(...await (load())); }",
				FileName: "example.js",
				Output:   []string{"async function f() { fn(...(await (load()))); }"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 28, 1, 42)},
			},
			{
				Code:            "fn(...await (load()));",
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{"fn(...(await (load())));"},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 7, 1, 21)},
			},
			{
				Code:            "fn(...await [1, 2]);",
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{"fn(...(await [1, 2]));"},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 7, 1, 19)},
			},
			{
				Code:            "fn(...await `abc`);",
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{"fn(...(await `abc`));"},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 7, 1, 18)},
			},
			{
				Code:     "export {}; fn(...await (load()));",
				FileName: "example.js",
				Output:   []string{"export {}; fn(...(await (load())));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 18, 1, 32)},
			},
			// Top-level `await /regex/` in module mode without `import`/`export`:
			// parentheses must wrap the full `AwaitExpression`, never cut inside the regex.
			{
				Code:            `console.log(...await /a,b/g.exec("a,b"));`,
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{`console.log(...(await /a,b/g.exec("a,b")));`},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 16, 1, 40)},
			},
			{
				Code:            `console.log(...await/a,b/g.exec("a,b"));`,
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{`console.log(...(await/a,b/g.exec("a,b")));`},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 16, 1, 39)},
			},
			{
				Code:            `console.log(await /id(...foo|bar)/g.test("id` + `bar"), ...x && y);`,
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{`console.log(await /id(...foo|bar)/g.test("id` + `bar"), ...(x && y));`},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 55, 1, 61)},
			},
			{
				Code:            `console.log(.../* keep */ await /a,b/g.exec("a,b"));`,
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{`console.log(...(/* keep */ await /a,b/g.exec("a,b")));`},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 27, 1, 51)},
			},
			{
				Code:            "console.log(...\n// @ts-expect-error\nawait /a,b/g.exec(\"a,b\"));",
				FileName:        "example.ts",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(3, 1, 3, 25)},
			},
			{
				Code:            `console.log(...cond ? [...await /a,b/g.exec("a,b")] : other);`,
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output: []string{
					`console.log(...(cond ? [...await /a,b/g.exec("a,b")] : other));`,
					`console.log(...(cond ? [...(await /a,b/g.exec("a,b"))] : other));`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					spreadParenError(1, 16, 1, 60),
					spreadParenError(1, 27, 1, 51),
				},
			},
			{
				Code:            `<Component {...await /a|b/g.exec("a") || fallback} />;`,
				FileName:        "example.jsx",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{`<Component {...(await /a|b/g.exec("a") || fallback)} />;`},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 16, 1, 50)},
			},
			{
				Code:            "await init(); fn(.../** @type {string[]} */ ([...a && b]));",
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{"await init(); fn(.../** @type {string[]} */ ([...(a && b)]));"},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 50, 1, 56)},
			},
			{
				Code:            "#!/usr/bin/env node\nconsole.log(...await /a,b/g.exec(\"a,b\"));",
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{"#!/usr/bin/env node\nconsole.log(...(await /a,b/g.exec(\"a,b\")));"},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(2, 16, 2, 40)},
			},
			// Top-level `await /regex/` in module mode without `import`/`export` where wrapping in `(...)`
			// would fail host parsing: reports exact ESM range and withholds autofix.
			{
				Code:            `const obj = { ...await /a, b: 1/g };`,
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 18, 1, 34)},
			},
			// Top-level `await /regex/` inside object and class computed keys in ES modules
			// (`.mjs`, `.js` with or without `export {}`, and `export const`): parentheses must
			// wrap the full `AwaitExpression`, never cut inside the regex literal.
			{
				Code:            `const table = { [String(...await /a,b/g.exec("a,b"))]: 1 };`,
				FileName:        "sample.mjs",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{`const table = { [String(...(await /a,b/g.exec("a,b")))]: 1 };`},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 28, 1, 52)},
			},
			{
				Code:            `export {}; const table = { [String(...await /a,b/g.exec("a,b"))]: 1 };`,
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{`export {}; const table = { [String(...(await /a,b/g.exec("a,b")))]: 1 };`},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 39, 1, 63)},
			},
			{
				Code:            `const table = { [String(...await /a,b/g.exec("a,b"))]: 1 };`,
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{`const table = { [String(...(await /a,b/g.exec("a,b")))]: 1 };`},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 28, 1, 52)},
			},
			{
				Code:            `export const table = { [String(...await /a,b/g.exec("a,b"))]: 1 };`,
				FileName:        "sample.mjs",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{`export const table = { [String(...(await /a,b/g.exec("a,b")))]: 1 };`},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 35, 1, 59)},
			},
			{
				Code:            `class C { [String(...await /a,b/g.exec("a,b"))] = 1; }`,
				FileName:        "sample.mjs",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{`class C { [String(...(await /a,b/g.exec("a,b")))] = 1; }`},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 22, 1, 46)},
			},
			{
				Code:            `class C { [String(...await /a,b/g.exec("a,b"))]() {} }`,
				FileName:        "sample.mjs",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{`class C { [String(...(await /a,b/g.exec("a,b")))]() {} }`},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 22, 1, 46)},
			},
			{
				Code:            `const C = class { static get [String(...await /a,b/g.exec("a,b"))]() { return 1; } };`,
				FileName:        "sample.mjs",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{`const C = class { static get [String(...(await /a,b/g.exec("a,b")))]() { return 1; } };`},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 41, 1, 65)},
			},
			{
				Code:            `@dec({ [String(...await /a,b/g.exec("a,b"))]: 1 }) export class C {}`,
				FileName:        "example.ts",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{`@dec({ [String(...(await /a,b/g.exec("a,b")))]: 1 }) export class C {}`},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 19, 1, 43)},
			},
			// Real spread inside method/constructor/setter parameter decorators wraps the full `await /regex/`.
			{
				Code:            "class C {\n  run(@tag({ [key(...await /a,b/g.exec(\"a,b\")!)]: 1 }) n: number) {}\n}\nexport {};",
				FileName:        "example.ts",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{"class C {\n  run(@tag({ [key(...(await /a,b/g.exec(\"a,b\")!))]: 1 }) n: number) {}\n}\nexport {};"},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(2, 22, 2, 47)},
			},
			{
				Code:            "class C {\n  constructor(@tag({ [key(...await /a,b/g.exec(\"a,b\")!)]: 1 }) n: number) {}\n  set value(@tag({ [key(...await /a,b/g.exec(\"a,b\")!)]: 1 }) v: number) {}\n}\nexport {};",
				FileName:        "example.ts",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{"class C {\n  constructor(@tag({ [key(...(await /a,b/g.exec(\"a,b\")!))]: 1 }) n: number) {}\n  set value(@tag({ [key(...(await /a,b/g.exec(\"a,b\")!))]: 1 }) v: number) {}\n}\nexport {};"},
				Errors: []rule_tester.InvalidTestCaseError{
					spreadParenError(2, 30, 2, 55),
					spreadParenError(3, 28, 3, 53),
				},
			},
			// Parameter initializers (unlike parameter decorators) are NOT in outer Await context.
			{
				Code:            "class C {\n  run(x = { [String(...await / 2 && [1], 4 / -2)]: 1 }) {}\n}\nexport {};",
				FileName:        "example.ts",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{"class C {\n  run(x = { [String(...(await / 2 && [1]), 4 / -2)]: 1 }) {}\n}\nexport {};"},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(2, 24, 2, 40)},
			},
			// Decorated anonymous and named default-exported classes preserve diagnostics both
			// when using property `.await` (no reparse) and real top-level `await` (expression wrap).
			{
				Code:            "const opts = { await: \"ready\" };\nexport default @tag({ [opts.await]: 1 }) class {\n  run(items?: string[]) { return [...items || []]; }\n}",
				FileName:        "example.ts",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{"const opts = { await: \"ready\" };\nexport default @tag({ [opts.await]: 1 }) class {\n  run(items?: string[]) { return [...(items || [])]; }\n}"},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(3, 38, 3, 49)},
			},
			{
				Code:            "export default @tag({ [String(...await /a,b/g.exec(\"a,b\")!)]: 1 }) class {\n  run(items?: string[]) { return [...items || []]; }\n}",
				FileName:        "example.ts",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{"export default @tag({ [String(...(await /a,b/g.exec(\"a,b\")!))]: 1 }) class {\n  run(items?: string[]) { return [...(items || [])]; }\n}"},
				Errors: []rule_tester.InvalidTestCaseError{
					spreadParenError(1, 34, 1, 59),
					spreadParenError(2, 38, 2, 49),
				},
			},
			{
				Code:            "@tag({ [String(...await /a,b/g.exec(\"a,b\")!)]: 1 }) export default class {\n  run(items?: string[]) { return [...items || []]; }\n}",
				FileName:        "example.ts",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{"@tag({ [String(...(await /a,b/g.exec(\"a,b\")!))]: 1 }) export default class {\n  run(items?: string[]) { return [...(items || [])]; }\n}"},
				Errors: []rule_tester.InvalidTestCaseError{
					spreadParenError(1, 19, 1, 44),
					spreadParenError(2, 38, 2, 49),
				},
			},
			{
				Code:            "export default @tag({ [String(...await /a,b/g.exec(\"a,b\")!)]: 1 }) class Named {\n  run(items?: string[]) { return [...items || []]; }\n}",
				FileName:        "example.ts",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{"export default @tag({ [String(...(await /a,b/g.exec(\"a,b\")!))]: 1 }) class Named {\n  run(items?: string[]) { return [...(items || [])]; }\n}"},
				Errors: []rule_tester.InvalidTestCaseError{
					spreadParenError(1, 34, 1, 59),
					spreadParenError(2, 38, 2, 49),
				},
			},
			{
				Code:            "export default @tag({ [String(...await /a,b/g.exec(\"a,b\")!)]: 1 }) abstract class {\n  run(items?: string[]) { return [...items || []]; }\n}",
				FileName:        "example.ts",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{"export default @tag({ [String(...(await /a,b/g.exec(\"a,b\")!))]: 1 }) abstract class {\n  run(items?: string[]) { return [...(items || [])]; }\n}"},
				Errors: []rule_tester.InvalidTestCaseError{
					spreadParenError(1, 34, 1, 59),
					spreadParenError(2, 38, 2, 49),
				},
			},
			// Computed key inside a spread argument whose regex crosses `}`: reports exact ESM range
			// without inserting `)` inside the regex literal.
			{
				Code:            `fn(...cond || { [await /a]: 1 }, { [[b]/g]: 2 });`,
				FileName:        "sample.mjs",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{`fn(...(cond || { [await /a]: 1 }, { [[b]/g]: 2 }));`},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 7, 1, 48)},
			},
			// Computed key whose parenthesized spread would fail host parsing: reports exact ESM range
			// and withholds autofix.
			{
				Code:            `const table = { [{ ...await /a, b: 1/g }.x]: 1 };`,
				FileName:        "sample.mjs",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 23, 1, 39)},
			},
			// Class field initializers are not in top-level Await context (`await` stays an identifier).
			{
				Code:            `class C { x = { [String(...await / 2 && [1], 4 / -2)]: 1 }; }`,
				FileName:        "sample.mjs",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{`class C { x = { [String(...(await / 2 && [1]), 4 / -2)]: 1 }; }`},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 28, 1, 44)},
			},
			// Class static blocks still check ordinary spreads alongside top-level `await` or computed keys.
			{
				Code:            "class Cache {\n  static { this.items = [...items || []]; }\n}\nawait Promise.resolve();",
				FileName:        "sample.mjs",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{"class Cache {\n  static { this.items = [...(items || [])]; }\n}\nawait Promise.resolve();"},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(2, 29, 2, 40)},
			},
			{
				Code:            "class Cache {\n  [String(...await /a,b/g.exec(\"a,b\"))] = 1;\n  static { this.items = [...items || []]; }\n}",
				FileName:        "sample.mjs",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{"class Cache {\n  [String(...(await /a,b/g.exec(\"a,b\")))] = 1;\n  static { this.items = [...(items || [])]; }\n}"},
				Errors: []rule_tester.InvalidTestCaseError{
					spreadParenError(2, 14, 2, 38),
					spreadParenError(3, 29, 3, 40),
				},
			},
			{
				Code:            "class Cache {\n  static { this.items = [...items || []]; }\n}\nawait Promise.resolve();",
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Output:          []string{"class Cache {\n  static { this.items = [...(items || [])]; }\n}\nawait Promise.resolve();"},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(2, 29, 2, 40)},
			},
			// CommonJS computed key keeps division semantics and autofixes cleanly.
			{
				Code:     "const await = 2;\nconst table = { [String(...await / 2 && [1], 4 / -2)]: 1 };",
				FileName: "sample.cjs",
				Output:   []string{"const await = 2;\nconst table = { [String(...(await / 2 && [1]), 4 / -2)]: 1 };"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(2, 28, 2, 44)},
			},
			// Explicit script mode preserves Identifier `await` and division semantics.
			{
				Code:            `console.log(...await /a,b/g.exec("a,b"));`,
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Output:          []string{`console.log(...(await /a),b/g.exec("a,b"));`},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 16, 1, 24)},
			},
			{
				Code:            `console.log(await /id(...foo|bar)/g.test("id` + `bar"));`,
				FileName:        "example.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Output:          []string{`console.log(await /id(...(foo|bar))/g.test("id` + `bar"));`},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(1, 26, 1, 33)},
			},
			// CommonJS `.cjs` / `.cts` (and `.mjs` with explicit script mode) where tsgo forces
			// ExternalModuleIndicator by extension: `await` is an identifier so `/` stays division.
			// When wrapping in `(...)` would fail host `.cjs` parsing, the exact range is reported
			// and the autofix is withheld instead of corrupting the following argument.
			{
				Code:     "const await = 2;\nconsole.log(...await / 2 && [1], 4 / -2);",
				FileName: "sample.cjs",
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(2, 16, 2, 32)},
			},
			{
				Code:            "const await = 2;\nconsole.log(...await / 2 && [1], 4 / -2);",
				FileName:        "sample.cjs",
				LanguageOptions: rule.LanguageOptions{SourceType: "commonjs"},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(2, 16, 2, 32)},
			},
			{
				Code:     "const fs = require(\"fs\");\nconst await = 2;\nconsole.log(...await / 2 && [1], 4 / -2);",
				FileName: "sample.cjs",
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(3, 16, 3, 32)},
			},
			{
				Code:            "const await = 2;\nconsole.log(...await / 2 && [1], 4 / -2);",
				FileName:        "sample.cts",
				LanguageOptions: rule.LanguageOptions{SourceType: "commonjs"},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(2, 16, 2, 32)},
			},
			{
				Code:            "const await = 2;\nconsole.log(...await / 2 && [1], 4 / -2);",
				FileName:        "sample.mjs",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors:          []rule_tester.InvalidTestCaseError{spreadParenError(2, 16, 2, 32)},
			},
			// CommonJS `.cjs` spreads whose parenthesized output parses cleanly still autofix.
			{
				Code:     "const await = 2;\nconsole.log(...await + 2);",
				FileName: "sample.cjs",
				Output:   []string{"const await = 2;\nconsole.log(...(await + 2));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(2, 16, 2, 25)},
			},
			{
				Code:     "const await = 2;\nconsole.log(...await / 2 && 1 / -2 && [1]);",
				FileName: "sample.cjs",
				Output:   []string{"const await = 2;\nconsole.log(...(await / 2 && 1 / -2 && [1]));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(2, 16, 2, 42)},
			},
			{
				Code:     "const await = 2;\nconsole.log(await / fn(...a + b) / -2);",
				FileName: "sample.cjs",
				Output:   []string{"const await = 2;\nconsole.log(await / fn(...(a + b)) / -2);"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(2, 27, 2, 32)},
			},
			{
				Code:     "const await = 2;\nconsole.log(...await / 2 && [...a + b], 4 / -2);",
				FileName: "sample.cjs",
				Output:   []string{"const await = 2;\nconsole.log(...await / 2 && [...(a + b)], 4 / -2);"},
				Errors: []rule_tester.InvalidTestCaseError{
					spreadParenError(2, 16, 2, 39),
					spreadParenError(2, 33, 2, 38),
				},
			},
			{
				Code:     "function* g() { fn(...yield (source)); }",
				FileName: "example.js",
				Output:   []string{"function* g() { fn(...(yield (source))); }"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 23, 1, 37)},
			},
			{
				Code:     "fn(...(a) ? b : (c));",
				FileName: "example.js",
				Output:   []string{"fn(...((a) ? b : (c)));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 7, 1, 20)},
			},

			// JavaScript JSDoc cast on left operand only: outer binary expression still requires parentheses.
			{
				Code:     "fn(.../** @type {string} */ (first) + second);",
				FileName: "example.js",
				Output:   []string{"fn(...(/** @type {string} */ (first) + second));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 29, 1, 45)},
			},

			// JSX spread attributes with binary/conditional/assignment/TS assertions (including binary wrapping await).
			{
				Code:     "<Component {...await a || b} />;",
				FileName: "example.jsx",
				Output:   []string{"<Component {...(await a || b)} />;"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 16, 1, 28)},
			},
			{
				Code:     "<Component {...props as Record<string, unknown>} />;",
				FileName: "example.tsx",
				Output:   []string{"<Component {...(props as Record<string, unknown>)} />;"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 16, 1, 48)},
			},
			{
				Code:     "<Component {...props satisfies Record<string, unknown>} />;",
				FileName: "example.tsx",
				Output:   []string{"<Component {...(props satisfies Record<string, unknown>)} />;"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 16, 1, 55)},
			},
			{
				Code:     "<Component {...cond ? a : b} />;",
				FileName: "example.jsx",
				Output:   []string{"<Component {...(cond ? a : b)} />;"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 16, 1, 28)},
			},
			{
				Code:     "<Component {...p = fallback} />;",
				FileName: "example.jsx",
				Output:   []string{"<Component {...(p = fallback)} />;"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 16, 1, 28)},
			},
			// Outermost comma expression wrapping yield in JSX spread attribute is reported.
			{
				Code:     "function* render() { return <Component {...yield a, b} />; }",
				FileName: "example.jsx",
				Output:   []string{"function* render() { return <Component {...(yield a, b)} />; }"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 44, 1, 54)},
			},
			// Nested non-JSX spread inside a JSX spread attribute still checks await.
			{
				Code:     "async function render() { return <Component {...{ ...await load() }} />; }",
				FileName: "example.jsx",
				Output:   []string{"async function render() { return <Component {...{ ...(await load()) }} />; }"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 54, 1, 66)},
			},

			// Comment placement and @ts-expect-error / @ts-ignore handling.
			{
				Code:     "<Component { /* before */ ... /* after */ a && b } />;",
				FileName: "example.jsx",
				Output:   []string{"<Component { /* before */ ... (/* after */ a && b) } />;"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 43, 1, 49)},
			},
			{
				Code:     "<Component { /* @ts-ignore */ ...a && b } />;",
				FileName: "example.tsx",
				Output:   []string{"<Component { /* @ts-ignore */ ...(a && b) } />;"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 34, 1, 40)},
			},
			{
				Code:     "<Component {...\n// @ts-expect-error\na && b} />;",
				FileName: "example.tsx",
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(3, 1, 3, 7)},
			},
			{
				Code:     "const obj = {...\n/* @ts-ignore */\na && b};",
				FileName: "example.ts",
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(3, 1, 3, 7)},
			},
			{
				Code:     "const obj = { /* before */ ... /* after */ a && b };",
				FileName: "example.js",
				Output:   []string{"const obj = { /* before */ ... (/* after */ a && b) };"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 44, 1, 50)},
			},
			{
				Code:     "const values = [... // note\n// @ts-ignore\n1 + 2];",
				FileName: "example.ts",
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(3, 1, 3, 6)},
			},
			{
				Code:     "const values = [.../* a */ /* @ts-ignore */ 1 + 2];",
				FileName: "example.ts",
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 45, 1, 50)},
			},
			{
				Code:     "const values = [.../* note @ts-ignore here */ a + b];",
				FileName: "example.ts",
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 47, 1, 52)},
			},
			{
				Code:     "const values = [.../* @ts-nocheck */ a + b];",
				FileName: "example.ts",
				Output:   []string{"const values = [...(/* @ts-nocheck */ a + b)];"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 38, 1, 43)},
			},
			{
				Code:     "const values = [.../* @TS-IGNORE */ a + b];",
				FileName: "example.ts",
				Output:   []string{"const values = [...(/* @TS-IGNORE */ a + b)];"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 37, 1, 42)},
			},
			{
				Code:     "fn(...a + b // trailing\n);",
				FileName: "example.js",
				Output:   []string{"fn(...(a + b) // trailing\n);"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 7, 1, 12)},
			},
			{
				Code:     "fn(...a + b /* @ts-expect-error */);",
				FileName: "example.ts",
				Output:   []string{"fn(...(a + b) /* @ts-expect-error */);"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 7, 1, 12)},
			},
			{
				Code:     "fn(...a + /* @ts-expect-error */ b);",
				FileName: "example.ts",
				Output:   []string{"fn(...(a + /* @ts-expect-error */ b));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(1, 7, 1, 35)},
			},
			{
				Code:     "fn(.../* first */\n/* second */ a + b);",
				FileName: "example.js",
				Output:   []string{"fn(...(/* first */\n/* second */ a + b));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(2, 14, 2, 19)},
			},
			{
				Code:     "fn(.../* first */\u2028/* @ts-ignore */\na + b);",
				FileName: "example.ts",
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(3, 1, 3, 6)},
			},
			{
				Code:     "fn(...\n  // indented\n  a + b);",
				FileName: "example.js",
				Output:   []string{"fn(...\n  (// indented\n  a + b));"},
				Errors:   []rule_tester.InvalidTestCaseError{spreadParenError(3, 3, 3, 8)},
			},

			// Adjacent non-overlapping spreads fix in a single pass.
			{
				Code:     "fn(...a + b, ...c && d);",
				FileName: "example.js",
				Output:   []string{"fn(...(a + b), ...(c && d));"},
				Errors: []rule_tester.InvalidTestCaseError{
					spreadParenError(1, 7, 1, 12),
					spreadParenError(1, 17, 1, 23),
				},
			},

			// Deeply nested overlapping spreads converge cleanly across passes.
			{
				Code:     "fn(...a ? [...b ? {...c && d} : e] : f);",
				FileName: "example.js",
				Output: []string{
					"fn(...(a ? [...b ? {...c && d} : e] : f));",
					"fn(...(a ? [...(b ? {...c && d} : e)] : f));",
					"fn(...(a ? [...(b ? {...(c && d)} : e)] : f));",
				},
				Errors: []rule_tester.InvalidTestCaseError{
					spreadParenError(1, 7, 1, 39),
					spreadParenError(1, 15, 1, 34),
					spreadParenError(1, 23, 1, 29),
				},
			},

			// Surrogate-pair UTF-16 column accounting and byte-offset fix accuracy.
			{
				Code:     `const prefix = "🎉"; fn(...a + b);`,
				FileName: "example.js",
				Output:   []string{`const prefix = "🎉"; fn(...(a + b));`},
				// "🎉" is 2 UTF-16 code units, so `a + b` starts at column 28.
				Errors: []rule_tester.InvalidTestCaseError{spreadParenError(1, 28, 1, 33)},
			},
		},
	)
}

func TestRequireSpreadParenthesesEditDemand(t *testing.T) {
	t.Parallel()

	const code = "const a = [...x && y];\nconst b = [...\n// @ts-expect-error\n1 + 2];\n"
	const expectedFixed = "const a = [...(x && y)];\nconst b = [...\n// @ts-expect-error\n1 + 2];\n"

	for _, tc := range []struct {
		name    string
		demand  rule.EditDemand
		wantFix bool
	}{
		{"none", rule.EditDemandNone, false},
		{"autofix", rule.EditDemandAutofix, true},
		{"suggestion", rule.EditDemandSuggestion, false},
		{"all", rule.EditDemandAll, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			diagnostics := runRequireSpreadParentheses(t, code, tc.demand)
			assert.Equal(t, 2, len(diagnostics))

			first, second := diagnostics[0], diagnostics[1]
			assert.Equal(t, require_spread_parentheses.RequireSpreadParenthesesRule.Name, first.RuleName)
			assert.Equal(t, "require-spread-parentheses", first.Message.Id)
			assert.Equal(t, "Wrap the spread argument in parentheses.", first.Message.Description)
			assert.Assert(t, first.Suggestions == nil)
			assert.Assert(t, second.Suggestions == nil)
			// Second diagnostic has a leading @ts-expect-error comment and never attaches fixes.
			assert.Assert(t, second.FixesPtr == nil)

			if tc.wantFix {
				assert.Assert(t, first.FixesPtr != nil)
				assert.Equal(t, 2, len(first.Fixes()))
			} else {
				assert.Assert(t, first.FixesPtr == nil)
				assert.Equal(t, 0, len(first.Fixes()))
			}

			output, unapplied, fixed := linter.ApplyRuleFixes(code, diagnostics)
			assert.Equal(t, tc.wantFix, fixed)
			if tc.wantFix {
				assert.Equal(t, expectedFixed, output)
				assert.Equal(t, 1, len(unapplied))
			} else {
				assert.Equal(t, code, output)
				assert.Equal(t, 2, len(unapplied))
			}
		})
	}
}

func runRequireSpreadParentheses(t *testing.T, code string, demand rule.EditDemand) []rule.RuleDiagnostic {
	t.Helper()

	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "file.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	host := hostfs.CreateCompilerHost(root.Dir, fs)

	prog, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	assert.NilError(t, err)

	sf := prog.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	assert.Assert(t, sf != nil)

	var diagnostics []rule.RuleDiagnostic
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{lintprogram.NewFromCompiler(prog)},
		TargetsByProgram: [][]string{{sf.FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     require_spread_parentheses.RequireSpreadParenthesesRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return require_spread_parentheses.RequireSpreadParenthesesRule.Run(ctx, nil)
				},
			}}
		},
	})
	assert.NilError(t, err)
	_, err = linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer: rule.DiagnosticConsumer{
			Demand: demand,
			Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
		},
	})
	assert.NilError(t, err)

	return diagnostics
}
