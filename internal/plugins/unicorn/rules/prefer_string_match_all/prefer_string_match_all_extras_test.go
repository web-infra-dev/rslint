package prefer_string_match_all_test

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_string_match_all"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestPreferStringMatchAllExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&prefer_string_match_all.PreferStringMatchAllRule,
		[]rule_tester.ValidTestCase{
			// Exported and ambient declarations must not be rewritten.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nexport let match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "export const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}\nexport { match };",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}\nexport { regexp };",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\ndeclare let match: RegExpExecArray | null;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.ts",
			},
			{
				Code:     "namespace Foo {\n\texport const regexp = /foo/g;\n\tconst string = 'foo foo';\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {}\n}",
				FileName: "file.ts",
			},
			{
				Code:     "namespace Foo {\n\tconst regexp = /foo/g;\n\tconst string = 'foo foo';\n\texport let match;\n\twhile ((match = regexp.exec(string)) !== null) {}\n}",
				FileName: "file.ts",
			},
			// TypeScript type queries outside the loop / condition.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}\ntype M = typeof match;",
				FileName: "file.ts",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}\ntype R = typeof regexp;",
				FileName: "file.ts",
			},
			{
				Code:     "type match = number;\nconst regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}\nconst x: match = 1;",
				FileName: "file.ts",
			},
			// Switch cases are not block statement lists.
			{
				Code:     "switch (x) {\n\tcase 1:\n\t\tconst regexp = /foo/g;\n\t\tconst string = 'foo foo';\n\t\tlet match;\n\t\twhile ((match = regexp.exec(string)) !== null) {}\n}",
				FileName: "file.js",
			},
			// Delayed scopes in tsgo (object methods/accessors, parameter defaults, class elements, static blocks).
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tobjects.push({ method() { return match; } });\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tobjects.push({ get value() { return match; } });\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tobjects.push({ set value(v) { log(match, v); } });\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tobjects.push({ method(v = match) { return v; } });\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tcallbacks.push(class { [match[0]]() {} });\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tcallbacks.push(class { static { console.log(match); } });\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tfunction read() { return match; }\n}",
				FileName: "file.js",
			},
			// All write-reference forms to `match` inside loop body.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\t[match] = other;\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\t({ match = fallback } = other);\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tfor (match of other) {}\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tfor (match in other) {}\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tmatch++;\n}",
				FileName: "file.js",
			},
			// Forward declarations / TDZ and mutable aliases feeding string or flags.
			{
				Code:     "const string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}\nconst regexp = /foo/g;",
				FileName: "file.js",
			},
			{
				Code:     "function run() {\n\tconst regexp = /foo/g;\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {}\n}\nconst string = 'foo foo';",
				FileName: "file.js",
			},
			{
				Code:     "function run() {\n\tconst string = raw;\n\tconst regexp = /foo/g;\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {}\n}\nconst raw = 'foo foo';",
				FileName: "file.js",
			},
			{
				Code:     "var raw = 'foo foo';\nglobalThis.raw = 123;\nconst string = raw;\nconst regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "let raw = 'foo foo';\nconst string = raw;\nconst regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "var flags = 'g';\nglobalThis.flags = '';\nconst regexp = new RegExp('foo', flags);\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "let flags = 'g';\nconst regexp = new RegExp('foo', flags);\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "let level = 1;\nconst re = new RegExp('a', (level, 'g'));\nconst text = 'a';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n\tbreak;\n}",
				FileName: "file.js",
			},
			{
				Code:     "let [level] = [1];\nconst re = new RegExp('a', 'g', (level, /b/));\nconst text = 'a';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n}",
				FileName: "file.js",
			},
			{
				Code:     "let options;\nconst re = new RegExp(/a/g, void options);\nconst text = 'a';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n\tbreak;\n}",
				FileName: "file.js",
			},
			// Annex B sloppy-mode block functions can shadow outer `string`, `flags`, or `RegExp`.
			{
				Code:            "const string = 'foo foo';\nfunction run() {\n\tif (false) {\n\t\tfunction string() {}\n\t}\n\tconst regexp = /foo/g;\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {}\n}",
				FileName:        "file.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			{
				Code:            "const flags = 'g';\nfunction run() {\n\tif (false) {\n\t\tfunction flags() {}\n\t}\n\tconst regexp = new RegExp('bar', flags);\n\tconst string = 'foo foo';\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {}\n}",
				FileName:        "file.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			{
				Code:            "function run() {\n\t{\n\t\tfunction RegExp() { return { exec() { return null; } }; }\n\t}\n\tconst regexp = new RegExp('foo', 'g');\n\tconst string = 'foo foo';\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {}\n}",
				FileName:        "file.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			{
				Code:            "const string = 'foo foo';\nfunction run() {\n\tswitch (0) {\n\t\tcase 0:\n\t\t\tfunction string() {}\n\t}\n\tconst regexp = /foo/g;\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {}\n}",
				FileName:        "file.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			{
				Code:            "function run() {\n\tswitch (0) {\n\t\tdefault:\n\t\t\tfunction RegExp() { return /foo/; }\n\t}\n\tconst regexp = new RegExp('foo', 'g');\n\tconst string = 'foo foo';\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {}\n}",
				FileName:        "file.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			// Mutated RegExp alias passed to `new RegExp(inner)` must still be skipped.
			{
				Code:     "const inner = /foo/g;\ninner.compile('bar', '');\nconst regexp = new RegExp(inner);\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			// Call-escaped mutable arrays/objects feeding `new RegExp` or `string`.
			{
				Code:     "function mutate(x) { x.length = 0; }\nconst arr = ['g'];\nmutate(arr);\nconst regexp = new RegExp('bar', `${arr}`);\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "function mutate(x) { x[Symbol.toPrimitive] = () => 1; }\nconst a = ['foo'];\nconst b = ['bar'];\nmutate(a);\nmutate(b);\nconst string = a + b;\nconst regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			// Shadowed RegExp, non-`new` RegExp, TS assertions, and constructor edge cases.
			{
				Code:     "const RegExp = CustomRegExp;\nconst regexp = new RegExp('foo', 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = RegExp('foo', 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new globalThis.RegExp('foo', 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp();\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp('foo');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp(/foo/g, 'i');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp(...['foo', 'g']);\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp('foo', 'g', ...extra);\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp('foo', 'g', sideEffect());\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp(['foo'], 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp({toString() { return 'foo'; }}, 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const inner = new RegExp('foo', 'g');\nconst regexp = new RegExp(inner);\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g as RegExp;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.ts",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = (regexp as RegExp).exec(string)) !== null) {}",
				FileName: "file.ts",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string as string)) !== null) {}",
				FileName: "file.ts",
			},
			{
				Code:     "const regexp = new RegExp('[', 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp('foo', 'gg');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp('foo', 'guv');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp(undefined, 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			// Lone surrogates in `new RegExp` match empty when optional.
			{
				Code:     "const regexp = new RegExp('\\uD83D?', 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp('\\uD83D?', 'gu');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp('\\uD83D?', 'gv');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp('\\\\\\uD83D?', 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			// ES2025 empty inline modifier groups must still be skipped.
			{
				Code:     "const regexp = new RegExp('(?i:)', 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp('(?i:foo|)', 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			// Raw astral character optional under `u` flag can match empty.
			{
				Code:     "const regexp = /😀?/gu;\nconst string = '😀';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			// Crossing a `with` scope can shadow the outer `string` binding.
			{
				Code:     "const string = 'foo foo';\nwith (obj) {\n\tconst regexp = /foo/g;\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {}\n}",
				FileName: "file.js",
			},
			// `using` declarations are not `let` or `const`.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nusing match = null;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.ts",
			},
			{
				Code:     "using regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.ts",
			},
			{
				Code:     "const regexp = /foo/g;\nusing string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.ts",
			},
			{
				Code:     "async function run() {\n\tawait using regexp = /foo/g;\n\tconst string = 'foo foo';\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {}\n}",
				FileName: "file.ts",
			},
			// Optional call, static bracket access, and parenthesized optional chain callee.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec?.(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp['exec'](string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = (regexp?.exec)(string)) !== null) {}",
				FileName: "file.js",
			},
			// Redeclared `let regexp` mutated in body.
			{
				Code:     "let regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tregexp = /bar/g;\n}",
				FileName: "file.js",
			},
			// Tagged template `String.raw` reads a member property in a `const` initializer.
			{
				Code:     "const regexp = /foo/g;\nconst string = String.raw`foo foo`;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const pattern = String.raw`foo`;\nconst regexp = new RegExp(pattern, 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			// TypeScript namespace exports compile to mutable properties (`N.x`), even when declared `const`.
			{
				Code:     "namespace N { export const text = 'aa'; }\nnamespace N {\n\tconst re = /a/g;\n\tlet match;\n\twhile ((match = re.exec(text)) !== null) {\n\t\tconsole.log(match.index);\n\t\tObject.assign(N, { text: '' });\n\t}\n}",
				FileName: "file.ts",
			},
			{
				Code:     "namespace N {\n\texport const text = 'aa';\n\tconst re = /a/g;\n\tlet match;\n\twhile ((match = re.exec(text)) !== null) {\n\t\tconsole.log(match.index);\n\t\tObject.assign(N, { text: '' });\n\t}\n}",
				FileName: "file.ts",
			},
			{
				Code:     "namespace N { export const flags = 'g'; }\nnamespace N {\n\tObject.assign(N, { flags: '' });\n\tconst re = new RegExp('a', flags);\n\tconst text = 'a';\n\tlet match;\n\twhile ((match = re.exec(text)) !== null) {\n\t\tconsole.log(match[0]);\n\t\tbreak;\n\t}\n}",
				FileName: "file.ts",
			},
			// `new RegExp` arguments with side effects (e.g. `Object.freeze`) and `for...of` alias mutations must be skipped.
			{
				Code:     "const base = /a/g;\nfor (const item of [base]) item.compile('a');\nconst re = new RegExp(Object.freeze(base));\nconst text = 'a';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n\tbreak;\n}",
				FileName: "file.js",
			},
			{
				Code:     "const base = /a/g;\nfor (const item of [base]) item.compile('a');\nconst re = new RegExp(base);\nconst text = 'a';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n\tbreak;\n}",
				FileName: "file.js",
			},
			{
				Code:     "const base = /a/g;\nconst re = new RegExp(Object.freeze(base));\nconst text = 'a';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n\tbreak;\n}",
				FileName: "file.js",
			},
			{
				Code:     "const base = /a/g;\nlet item;\nfor (item of [base]) item.compile('a');\nconst re = new RegExp(base);\nconst text = 'a';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n\tbreak;\n}",
				FileName: "file.js",
			},
			{
				Code:     "const base = /a/g;\nfor (const [item] of [[base]]) item.compile('a');\nconst re = new RegExp(base);\nconst text = 'a';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n\tbreak;\n}",
				FileName: "file.js",
			},
			// Ambient `declare namespace` implicitly exports `const` members and is ambient throughout.
			{
				Code:     "declare namespace N { const text = 'aa'; }\nnamespace N {\n\tconst re = /a/g;\n\tlet match;\n\twhile ((match = re.exec(text)) !== null) {\n\t\tconsole.log(match.index);\n\t}\n}",
				FileName: "file.ts",
			},
			{
				Code:     "export const string = 'foo foo';\ndeclare namespace N {\n\tconst regexp = /foo/g;\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {}\n}",
				FileName: "file.ts",
			},
			// Direct `eval` in the loop's enclosing scope can read or mutate `match` or `regexp`.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\teval('match = null');\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}\neval('match');",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(eval('regexp.lastIndex'));\n}",
				FileName: "file.js",
			},
			// Direct `eval` in an enclosing function or sibling block can inject `var` bindings in sloppy mode.
			{
				Code:     "const string = 'foo foo';\nfunction run() {\n\teval('var string = 123;');\n\t{\n\t\tconst regexp = /foo/g;\n\t\tlet match;\n\t\twhile ((match = regexp.exec(string)) !== null) { console.log(match); }\n\t}\n}",
				FileName: "file.js",
			},
			{
				Code:     "const string = 'foo foo';\nfunction run() {\n\t{ eval('var string = 123;'); }\n\t{\n\t\tconst regexp = /foo/g;\n\t\tlet match;\n\t\twhile ((match = regexp.exec(string)) !== null) { console.log(match); }\n\t}\n}",
				FileName: "file.js",
			},
			{
				Code:     "function run() {\n\teval('var RegExp = function() { return /foo/; };');\n\t{\n\t\tconst regexp = new RegExp('foo', 'g');\n\t\tconst string = 'foo foo';\n\t\tlet match;\n\t\twhile ((match = regexp.exec(string)) !== null) { console.log(match[0]); break; }\n\t}\n}",
				FileName: "file.js",
			},
			{
				Code:     "const string = 'foo foo';\nfunction run(x = eval('var string = 123;')) {\n\tconst regexp = /foo/g;\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) { console.log(match); }\n}",
				FileName: "file.js",
			},
			{
				Code:     "const string = 'foo foo';\nconst run = () => (eval('var string = 123;'), (() => {\n\tconst regexp = /foo/g;\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) { console.log(match); }\n})());",
				FileName: "file.js",
			},
			{
				Code:     "const string = 'foo foo';\nfunction run() {\n\tconst o = { [eval('var string = 123;')]() {} };\n\t{\n\t\tconst regexp = /foo/g;\n\t\tlet match;\n\t\twhile ((match = regexp.exec(string)) !== null) { console.log(match); }\n\t}\n}",
				FileName: "file.js",
			},
			// Direct `eval` in TS parameter decorator, class field computed key, or field decorator runs synchronously in enclosing variable scope.
			{
				Code:     "const string = 'foo foo';\nfunction run() {\n\tclass C {\n\t\tm(@eval('var string = 123; (() => {})') x: any) {}\n\t}\n\t{\n\t\tconst regexp = /foo/g;\n\t\tlet match;\n\t\twhile ((match = regexp.exec(string)) !== null) { console.log(match); }\n\t}\n}",
				FileName: "file.ts",
			},
			{
				Code:     "const string = 'foo foo';\nfunction run() {\n\tclass C {\n\t\t[eval('var string = 123;')] = 1;\n\t}\n\t{\n\t\tconst regexp = /foo/g;\n\t\tlet match;\n\t\twhile ((match = regexp.exec(string)) !== null) { console.log(match); }\n\t}\n}",
				FileName: "file.js",
			},
			{
				Code:     "const string = 'foo foo';\nfunction run() {\n\tclass C {\n\t\t@eval('var string = 123; (() => {})') x = 1;\n\t}\n\t{\n\t\tconst regexp = /foo/g;\n\t\tlet match;\n\t\twhile ((match = regexp.exec(string)) !== null) { console.log(match); }\n\t}\n}",
				FileName: "file.ts",
			},
			// Direct `eval` in a nested method or sibling function can mutate outer non-primitive `const` bindings.
			{
				Code:     "function run() {\n\tconst inner = /foo/g;\n\tconst o = { m() { eval(\"inner.compile('bar', '')\"); } };\n\to.m();\n\t{\n\t\tconst regexp = new RegExp(inner);\n\t\tconst string = 'foo foo';\n\t\tlet match;\n\t\twhile ((match = regexp.exec(string)) !== null) {\n\t\t\tconsole.log(match);\n\t\t\tbreak;\n\t\t}\n\t}\n}",
				FileName: "file.js",
			},
			{
				Code:     "const a = ['foo'];\nconst b = ['bar'];\nfunction mutate() { eval('a[Symbol.toPrimitive] = () => 1; b[Symbol.toPrimitive] = () => 1;'); }\nmutate();\nfunction run() {\n\tconst string = a + b;\n\tconst regexp = /foo/g;\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {\n\t\tconsole.log(match);\n\t}\n}",
				FileName: "file.js",
			},
			// `for...of` member/destructured/prototype-inherited alias mutating a RegExp.
			{
				Code:     "const base = /a/g;\nconst box = {};\nfor (box.re of [base]) box.re.compile('a');\nconst re = new RegExp(base);\nconst text = 'aa';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n\tbreak;\n}",
				FileName: "file.js",
			},
			{
				Code:     "const base = /a/g;\nconst box = {};\nfor ([box.re] of [[base]]) box.re.compile('a');\nconst re = new RegExp(base);\nconst text = 'aa';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n\tbreak;\n}",
				FileName: "file.js",
			},
			// Non-primitive aliases, mutable arrays/objects, and `String.raw` tagged templates are skipped.
			{
				Code:     "const inner = /foo/g;\nconst regexp = new RegExp(inner);\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const flags = ['g'];\nfor (const f of flags) {\n\tconsole.log(f);\n}\nconst re = new RegExp('foo', `${flags}`);\nconst text = 'foo foo';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp(String.raw`foo`, 'g');\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
			},
			{
				Code:     "const flags = ['g'];\nfunction reset(xs = flags) { xs.pop(); }\nreset();\nconst re = new RegExp('a', `${flags}`);\nconst text = 'a';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n\tbreak;\n}",
				FileName: "file.js",
			},
			{
				Code:     "const flags = ['g'];\nconst opts = {};\n[opts.flags] = [flags];\nopts.flags.pop();\nconst re = new RegExp('a', `${flags}`);\nconst text = 'a';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n\tbreak;\n}",
				FileName: "file.js",
			},
			{
				Code:     "const flags = ['g'];\nlet xs;\n({ xs = flags } = {});\nxs.pop();\nconst re = new RegExp('a', `${flags}`);\nconst text = 'a';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n\tbreak;\n}",
				FileName: "file.js",
			},
			{
				Code:     "const flags = ['g'];\nconst cfg = { get flags() { return flags; } };\ncfg.flags.length = 0;\nconst re = new RegExp('a', `${flags}`);\nconst text = 'a';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n\tbreak;\n}",
				FileName: "file.js",
			},
			{
				Code:     "const flags = ['g'];\ntry { throw { flags }; } catch (err) { err.flags.pop(); }\nconst re = new RegExp('a', `${flags}`);\nconst text = 'a';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n\tbreak;\n}",
				FileName: "file.js",
			},
			{
				Code:     "const flags = ['g'];\nvar alias = flags;\nvar alias;\nalias.pop();\nconst re = new RegExp('a', `${flags}`);\nconst text = 'a';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n\tbreak;\n}",
				FileName: "file.js",
			},
			{
				Code:     "const flags = ['g'];\nconst hooks = { run() {} };\nfunction apply() { hooks.run(flags); }\nfunction register(h) { h.run = xs => xs.pop(); }\nregister(hooks);\napply();\nconst re = new RegExp('a', `${flags}`);\nconst text = 'a';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n\tbreak;\n}",
				FileName: "file.js",
			},
			// Same-file merged ES module namespace shadowing outer bindings or global builtins.
			{
				Code:     "export {};\nconst flags = 'g';\nnamespace N { export const flags = ''; }\nnamespace N {\n\tconst re = new RegExp('foo', flags);\n\tconst string = 'foo foo';\n\tlet match;\n\twhile ((match = re.exec(string)) !== null) {}\n}",
				FileName: "file.ts",
			},
			{
				Code:     "export {};\nnamespace N { export class RegExp { constructor(_p: string, _f: string) {} exec(_s: string) { return null; } } }\nnamespace N {\n\tconst re = new RegExp('foo', 'g');\n\tconst string = 'foo foo';\n\tlet match;\n\twhile ((match = re.exec(string)) !== null) {}\n}",
				FileName: "file.ts",
			},
		},
		[]rule_tester.InvalidTestCase{
			// `let regexp` declared in the same scope and only used in condition.
			{
				Code:     "let regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"let regexp = /foo/g;\nconst string = 'foo foo';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			// Exported `const string` is immutable at ES module top level.
			{
				Code:     "export const string = 'foo foo';\nconst regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"export const string = 'foo foo';\nconst regexp = /foo/g;\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			// Multi-declarator `const` containing `regexp` and `string`.
			{
				Code:     "const regexp = /foo/g, string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g, string = 'foo foo';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(3, 1, 5, 2)},
			},
			// Static const expressions for pattern, flags, and string.
			{
				Code:     "const pattern = 'foo';\nconst flags = 'g';\nconst regexp = new RegExp(pattern, flags);\nconst string = 'foo' + 'foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"const pattern = 'foo';\nconst flags = 'g';\nconst regexp = new RegExp(pattern, flags);\nconst string = 'foo' + 'foo';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(6, 1, 8, 2)},
			},
			// `new RegExp` copying regex literal, `undefined` flags, and parenthesized callee.
			{
				Code:     "const regexp = new RegExp(/foo/g);\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"const regexp = new RegExp(/foo/g);\nconst string = 'foo foo';\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			{
				Code:     "const regexp = new (RegExp)(/foo/g, undefined);\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"const regexp = new (RegExp)(/foo/g, undefined);\nconst string = 'foo foo';\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			{
				Code:     "const regexp = new RegExp('a', 'g', /b/);\nconst string = 'a';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"const regexp = new RegExp('a', 'g', /b/);\nconst string = 'a';\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			{
				Code:     "const [level] = [1];\nconst regexp = new RegExp('a', 'g', (level, /b/));\nconst string = 'a';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"const [level] = [1];\nconst regexp = new RegExp('a', 'g', (level, /b/));\nconst string = 'a';\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(5, 1, 5, 50)},
			},
			{
				Code:     "let options;\nconst regexp = new RegExp('a', true ? 'g' : options);\nconst string = 'a';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"let options;\nconst regexp = new RegExp('a', true ? 'g' : options);\nconst string = 'a';\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(5, 1, 5, 50)},
			},
			// `new RegExp(/foo/i, 'g')` and static template literal.
			{
				Code:     "const regexp = new RegExp(/foo/i, 'g');\nconst string = `foo${'foo'}`;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"const regexp = new RegExp(/foo/i, 'g');\nconst string = `foo${'foo'}`;\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			// Primitive coercion in `new RegExp` and empty static string.
			{
				Code:     "const regexp = new RegExp(null, 'g');\nconst string = '';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"const regexp = new RegExp(null, 'g');\nconst string = '';\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			// Global + sticky (`gy`) preserves behavior with `matchAll`.
			{
				Code:     "const regexp = /foo/gy;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/gy;\nconst string = 'foo foo';\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			// Raw astral optional without `u` flag cannot match empty (high surrogate unquantified).
			{
				Code:     "const regexp = /😀?/g;\nconst string = '😀';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"const regexp = /😀?/g;\nconst string = '😀';\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			// Legacy Annex B escapes without `u`/`v` flags cannot match empty.
			{
				Code:     "const re = /\\k<x>/g;\nconst text = 'k<x>';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match.index);\n}",
				FileName: "file.js",
				Output:   []string{"const re = /\\k<x>/g;\nconst text = 'k<x>';\nfor (const match of text.matchAll(re)) {\n\tconsole.log(match.index);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			{
				Code:     "const re = /\\400?/g;\nconst text = ' 0';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match.index);\n}",
				FileName: "file.js",
				Output:   []string{"const re = /\\400?/g;\nconst text = ' 0';\nfor (const match of text.matchAll(re)) {\n\tconsole.log(match.index);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			// Class static block and TypeScript namespace block.
			{
				Code:     "class A {\n\tstatic {\n\t\tconst regexp = /foo/g;\n\t\tconst string = 'foo foo';\n\t\tlet match;\n\t\twhile ((match = regexp.exec(string)) !== null) {\n\t\t\tconsole.log(match);\n\t\t}\n\t}\n}",
				FileName: "file.js",
				Output:   []string{"class A {\n\tstatic {\n\t\tconst regexp = /foo/g;\n\t\tconst string = 'foo foo';\n\t\tfor (const match of string.matchAll(regexp)) {\n\t\t\tconsole.log(match);\n\t\t}\n\t}\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(6, 3, 8, 4)},
			},
			{
				Code:     "namespace Foo {\n\tconst regexp = /foo/g;\n\tconst string = 'foo foo';\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {\n\t\tconsole.log(match);\n\t}\n}",
				FileName: "file.ts",
				Output:   []string{"namespace Foo {\n\tconst regexp = /foo/g;\n\tconst string = 'foo foo';\n\tfor (const match of string.matchAll(regexp)) {\n\t\tconsole.log(match);\n\t}\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(5, 2, 7, 3)},
			},
			// Unused merged type alias sharing name with `let match;` does not block rewrite.
			{
				Code:     "type match = number;\nconst regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.ts",
				Output:   []string{"type match = number;\nconst regexp = /foo/g;\nconst string = 'foo foo';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(5, 1, 7, 2)},
			},
			// Synchronously evaluated object method computed key and class extends clause.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tobjects.push({ [match[0]]() {} });\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foo foo';\nfor (const match of string.matchAll(regexp)) {\n\tobjects.push({ [match[0]]() {} });\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tclasses.push(class extends Base(match) {});\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foo foo';\nfor (const match of string.matchAll(regexp)) {\n\tclasses.push(class extends Base(match) {});\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			// Shadowed `match` inside nested closure does not capture the loop binding.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tcallbacks.push((match) => match);\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foo foo';\nfor (const match of string.matchAll(regexp)) {\n\tcallbacks.push((match) => match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			// Parenthesized callee/operands, single-statement body, and ASI.
			{
				Code:     "const regexp = (/foo/g)\nconst string = 'foo foo'\nlet match\nwhile (((match) = ((regexp).exec)((string))) !== (null)) console.log(match)",
				FileName: "file.js",
				Output:   []string{"const regexp = (/foo/g)\nconst string = 'foo foo'\nfor (const match of string.matchAll(regexp)) console.log(match)"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 76)},
			},
			// JSDoc casts in JS files.
			{
				Code:     "const regexp = /** @type {RegExp} */ (/foo/g);\nconst string = /** @type {string} */ ('foo foo');\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"const regexp = /** @type {RegExp} */ (/foo/g);\nconst string = /** @type {string} */ ('foo foo');\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = (/** @type {RegExp} */ (regexp)).exec(string)) !== null) {}",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 76)},
			},
			// Comment boundaries: leading comment and post-header comment preserved; inner comments withhold autofix.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\n// before\nlet match;\nwhile ((match = regexp.exec(string)) !== null) /* after */ {}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foo foo';\n// before\nfor (const match of string.matchAll(regexp)) /* after */ {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(5, 1, 5, 62)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet /* keep */ match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\n/* keep */\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(5, 1, 5, 50)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = (/* keep */ regexp).exec(string)) !== null) {}",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 63)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(/* keep */ string)) !== null) {}",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 61)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null /* keep */) {}",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 61)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match: /* keep */ RegExpExecArray | null;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			// Definite assignment assertion and `as const` initializer.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo' as const;\nlet match!: RegExpExecArray | null;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.ts",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foo foo' as const;\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			// Multiple sequential loops sharing `const string`.
			{
				Code:     "const string = 'foo bar';\nconst re1 = /foo/g;\nlet m1;\nwhile ((m1 = re1.exec(string)) !== null) {}\nconst re2 = /bar/g;\nlet m2;\nwhile ((m2 = re2.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"const string = 'foo bar';\nconst re1 = /foo/g;\nfor (const m1 of string.matchAll(re1)) {}\nconst re2 = /bar/g;\nfor (const m2 of string.matchAll(re2)) {}"},
				Errors: []rule_tester.InvalidTestCaseError{
					expectedError(4, 1, 4, 44),
					expectedError(7, 1, 7, 44),
				},
			},
			// Astral character on the `while` line checks UTF-16 EndColumn accuracy.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) { /* 😀 */ }",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foo foo';\nfor (const match of string.matchAll(regexp)) { /* 😀 */ }"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 60)},
			},
			// Global lib name collisions in script files (`status`, `name`).
			{
				Code:     "const status = /foo/g;\nconst name = 'foo foo';\nlet match;\nwhile ((match = status.exec(name)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.ts",
				Output:   []string{"const status = /foo/g;\nconst name = 'foo foo';\nfor (const match of name.matchAll(status)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet status;\nwhile ((status = regexp.exec(string)) !== null) {\n\tconsole.log(status);\n}",
				FileName: "file.ts",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foo foo';\nfor (const status of string.matchAll(regexp)) {\n\tconsole.log(status);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			// Positive control: ES module namespace without shadowing exports allows `new RegExp`.
			{
				Code:     "export {};\nnamespace Foo {\n\tconst regexp = new RegExp('foo', 'g');\n\tconst string = 'foo foo';\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {\n\t\tconsole.log(match);\n\t}\n}",
				FileName: "file.ts",
				Output:   []string{"export {};\nnamespace Foo {\n\tconst regexp = new RegExp('foo', 'g');\n\tconst string = 'foo foo';\n\tfor (const match of string.matchAll(regexp)) {\n\t\tconsole.log(match);\n\t}\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(6, 2, 8, 3)},
			},
			// Positive control: unrelated function or sibling method body containing direct `eval` does not suppress loop.
			{
				Code:     "function unrelated() { eval('x'); }\nfunction run() {\n\tconst regexp = /foo/g;\n\tconst string = 'foo foo';\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {\n\t\tconsole.log(match);\n\t}\n}",
				FileName: "file.js",
				Output:   []string{"function unrelated() { eval('x'); }\nfunction run() {\n\tconst regexp = /foo/g;\n\tconst string = 'foo foo';\n\tfor (const match of string.matchAll(regexp)) {\n\t\tconsole.log(match);\n\t}\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(6, 2, 8, 3)},
			},
			{
				Code:     "function run() {\n\tconst o = { m() { eval('x'); } };\n\t{\n\t\tconst regexp = /foo/g;\n\t\tconst string = 'foo foo';\n\t\tlet match;\n\t\twhile ((match = regexp.exec(string)) !== null) {\n\t\t\tconsole.log(match);\n\t\t}\n\t}\n}",
				FileName: "file.js",
				Output:   []string{"function run() {\n\tconst o = { m() { eval('x'); } };\n\t{\n\t\tconst regexp = /foo/g;\n\t\tconst string = 'foo foo';\n\t\tfor (const match of string.matchAll(regexp)) {\n\t\t\tconsole.log(match);\n\t\t}\n\t}\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(7, 3, 9, 4)},
			},
			{
				Code:     "function run() {\n\tclass C { x = eval('x'); }\n\t{\n\t\tconst regexp = /foo/g;\n\t\tconst string = 'foo foo';\n\t\tlet match;\n\t\twhile ((match = regexp.exec(string)) !== null) {\n\t\t\tconsole.log(match);\n\t\t}\n\t}\n}",
				FileName: "file.js",
				Output:   []string{"function run() {\n\tclass C { x = eval('x'); }\n\t{\n\t\tconst regexp = /foo/g;\n\t\tconst string = 'foo foo';\n\t\tfor (const match of string.matchAll(regexp)) {\n\t\t\tconsole.log(match);\n\t\t}\n\t}\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(7, 3, 9, 4)},
			},
			{
				Code:     "function run() {\n\tclass C { accessor x = eval('x'); }\n\t{\n\t\tconst regexp = /foo/g;\n\t\tconst string = 'foo foo';\n\t\tlet match;\n\t\twhile ((match = regexp.exec(string)) !== null) {\n\t\t\tconsole.log(match);\n\t\t}\n\t}\n}",
				FileName: "file.ts",
				Output:   []string{"function run() {\n\tclass C { accessor x = eval('x'); }\n\t{\n\t\tconst regexp = /foo/g;\n\t\tconst string = 'foo foo';\n\t\tfor (const match of string.matchAll(regexp)) {\n\t\t\tconsole.log(match);\n\t\t}\n\t}\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(7, 3, 9, 4)},
			},
			// Preserves authored Unicode escape spelling of match identifier in autofix.
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foo foo';\nlet m\\u0061tch;\nwhile ((m\\u0061tch = regexp.exec(string)) !== null) {\n\tconsole.log(m\\u0061tch);\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foo foo';\nfor (const m\\u0061tch of string.matchAll(regexp)) {\n\tconsole.log(m\\u0061tch);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
		},
	)
}

func TestPreferStringMatchAllCrossFileMergedNamespaceShadow(t *testing.T) {
	cases := []struct {
		name           string
		fileA          string
		fileB          string
		wantTyped      int
		wantSourceOnly int
	}{
		{
			name:           "shadowed outer const string",
			fileA:          "namespace Foo {\n\texport const string: any = 123;\n}\n",
			fileB:          "const string = 'foo foo';\nnamespace Foo {\n\tconst regexp = /foo/g;\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {\n\t\tconsole.log(match);\n\t}\n}\n",
			wantTyped:      0,
			wantSourceOnly: 0,
		},
		{
			name:           "shadowed outer const flags",
			fileA:          "namespace Foo {\n\texport const flags: any = '';\n}\n",
			fileB:          "const flags = 'g';\nnamespace Foo {\n\tconst regexp = new RegExp('foo', flags);\n\tconst string = 'foo foo';\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {\n\t\tconsole.log(match);\n\t}\n}\n",
			wantTyped:      0,
			wantSourceOnly: 0,
		},
		{
			name:           "shadowed builtin undefined",
			fileA:          "namespace Foo {\n\texport const undefined = '';\n}\n",
			fileB:          "namespace Foo {\n\tconst regexp = new RegExp(/foo/g, undefined);\n\tconst string = 'foo foo';\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {\n\t\tconsole.log(match);\n\t\tbreak;\n\t}\n}\n",
			wantTyped:      0,
			wantSourceOnly: 0,
		},
		{
			name:           "shadowed builtin RegExp",
			fileA:          "namespace Foo {\n\texport class RegExp {\n\t\tconstructor(_p: string, _f: string) {}\n\t\texec(_s: string) { return null; }\n\t}\n}\n",
			fileB:          "namespace Foo {\n\tconst regexp = new RegExp('foo', 'g');\n\tconst string = 'foo foo';\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {\n\t\tconsole.log(match);\n\t}\n}\n",
			wantTyped:      0,
			wantSourceOnly: 0,
		},
		{
			name:           "unshadowed new RegExp in merged global namespace reports with type checker",
			fileA:          "namespace Foo {\n\texport const other = 1;\n}\n",
			fileB:          "namespace Foo {\n\tconst regexp = new RegExp('foo', 'g');\n\tconst string = 'foo foo';\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {\n\t\tconsole.log(match);\n\t}\n}\n",
			wantTyped:      1,
			wantSourceOnly: 0,
		},
		{
			name:           "shadowed builtin undefined in string initializer",
			fileA:          "namespace Foo {\n\texport const undefined: any = 1;\n}\n",
			fileB:          "namespace Foo {\n\tconst text = undefined ?? '1';\n\tconst re = /1/g;\n\tlet match;\n\twhile ((match = re.exec(text)) !== null) {\n\t\tconsole.log(match[0]);\n\t}\n}\n",
			wantTyped:      0,
			wantSourceOnly: 0,
		},
		{
			name:           "unshadowed builtin undefined in merged global namespace reports with type checker",
			fileA:          "namespace Foo {\n\texport const other = 1;\n}\n",
			fileB:          "namespace Foo {\n\tconst text = undefined ?? '1';\n\tconst re = /1/g;\n\tlet match;\n\twhile ((match = re.exec(text)) !== null) {\n\t\tconsole.log(match[0]);\n\t}\n}\n",
			wantTyped:      1,
			wantSourceOnly: 0,
		},
		{
			name:           "global script namespace with local regex literal and string still reports in both modes",
			fileA:          "namespace Foo {\n\texport const other = 1;\n}\n",
			fileB:          "namespace Foo {\n\tconst regexp = /foo/g;\n\tconst string = 'foo foo';\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {\n\t\tconsole.log(match);\n\t}\n}\n",
			wantTyped:      1,
			wantSourceOnly: 1,
		},
		{
			name:           "cross-file merged enum shadows outer const flags",
			fileA:          "enum E {\n\tflags = '',\n}\n",
			fileB:          "const flags = 'g';\nenum E {\n\tA = (() => {\n\t\tconst re = new RegExp('foo', flags);\n\t\tconst text = 'foo';\n\t\tlet match;\n\t\twhile ((match = re.exec(text)) !== null) {\n\t\t\tconsole.log(match[0]);\n\t\t\tbreak;\n\t\t}\n\t\treturn 0;\n\t})(),\n}\n",
			wantTyped:      0,
			wantSourceOnly: 0,
		},
		{
			name:           "cross-file merged enum shadows outer const string",
			fileA:          "enum E {\n\ttext = 123,\n}\n",
			fileB:          "const text = 'foo foo';\nenum E {\n\tA = (() => {\n\t\tconst re = /foo/g;\n\t\tlet match;\n\t\twhile ((match = re.exec(text as any)) !== null) {\n\t\t\tconsole.log(match[0]);\n\t\t}\n\t\treturn 0;\n\t})(),\n}\n",
			wantTyped:      0,
			wantSourceOnly: 0,
		},
		{
			name:           "cross-file merged enum shadows builtin undefined",
			fileA:          "enum E {\n\tundefined = '',\n}\n",
			fileB:          "enum E {\n\tA = (() => {\n\t\tconst re = new RegExp(/foo/g, undefined);\n\t\tconst text = 'foo';\n\t\tlet match;\n\t\twhile ((match = re.exec(text)) !== null) {\n\t\t\tconsole.log(match[0]);\n\t\t\tbreak;\n\t\t}\n\t\treturn 0;\n\t})(),\n}\n",
			wantTyped:      0,
			wantSourceOnly: 0,
		},
		{
			name:           "declare module augmentation shadows outer const in export namespace",
			fileA:          "import './ns_shadow_b';\ndeclare module './ns_shadow_b' {\n\tnamespace N {\n\t\texport const flags: string;\n\t}\n}\n",
			fileB:          "const flags = 'g';\nexport namespace N {\n\texport function run() {\n\t\tconst re = new RegExp('foo', flags);\n\t\tconst text = 'foo';\n\t\tlet match;\n\t\twhile ((match = re.exec(text)) !== null) {\n\t\t\tconsole.log(match[0]);\n\t\t\tbreak;\n\t\t}\n\t}\n}\n",
			wantTyped:      0,
			wantSourceOnly: 0,
		},
		{
			name:           "declare module augmentation shadows outer const in re-exported namespace",
			fileA:          "import './ns_shadow_b';\ndeclare module './ns_shadow_b' {\n\tnamespace N {\n\t\texport const flags: string;\n\t}\n}\n",
			fileB:          "const flags = 'g';\nnamespace N {\n\texport function run() {\n\t\tconst re = new RegExp('foo', flags);\n\t\tconst text = 'foo';\n\t\tlet match;\n\t\twhile ((match = re.exec(text)) !== null) {\n\t\t\tconsole.log(match[0]);\n\t\t\tbreak;\n\t\t}\n\t}\n}\nexport { N };\n",
			wantTyped:      0,
			wantSourceOnly: 0,
		},
		{
			name:           "declare module augmentation shadows outer const in export assignment namespace",
			fileA:          "import './ns_shadow_b';\ndeclare module './ns_shadow_b' {\n\texport const flags: string;\n}\n",
			fileB:          "const flags = 'g';\nnamespace N {\n\texport function run() {\n\t\tconst re = new RegExp('foo', flags);\n\t\tconst text = 'foo';\n\t\tlet match;\n\t\twhile ((match = re.exec(text)) !== null) {\n\t\t\tconsole.log(match[0]);\n\t\t\tbreak;\n\t\t}\n\t}\n}\nexport = N;\n",
			wantTyped:      0,
			wantSourceOnly: 0,
		},
		{
			name:           "declare module augmentation via export import alias shadows outer const",
			fileA:          "import './ns_shadow_b';\ndeclare module './ns_shadow_b' {\n\tnamespace X {\n\t\texport const flags: string;\n\t}\n}\n",
			fileB:          "const flags = 'g';\nnamespace A {\n\texport function run() {\n\t\tconst re = new RegExp('foo', flags);\n\t\tconst text = 'foo';\n\t\tlet match;\n\t\twhile ((match = re.exec(text)) !== null) {\n\t\t\tconsole.log(match[0]);\n\t\t\tbreak;\n\t\t}\n\t}\n}\nexport import X = A;\n",
			wantTyped:      0,
			wantSourceOnly: 0,
		},
		{
			name:           "declare module augmentation via nested export import shadows outer namespace const",
			fileA:          "import './ns_shadow_b';\ndeclare module './ns_shadow_b' {\n\tnamespace Outer {\n\t\tnamespace PublicInner {\n\t\t\texport const flags: string;\n\t\t}\n\t}\n}\n",
			fileB:          "export namespace Outer {\n\tconst flags = 'g';\n\tnamespace Inner {\n\t\texport function run() {\n\t\t\tconst re = new RegExp('foo', flags);\n\t\t\tconst text = 'foo';\n\t\t\tlet match;\n\t\t\twhile ((match = re.exec(text)) !== null) {\n\t\t\t\tconsole.log(match[0]);\n\t\t\t\tbreak;\n\t\t\t}\n\t\t}\n\t}\n\texport import PublicInner = Inner;\n}\n",
			wantTyped:      0,
			wantSourceOnly: 0,
		},
		{
			name:           "cross-file global script const flags rejected regardless of byte offset",
			fileA:          "const flags = 'g';\n",
			fileB:          "// padding comment so flags use sits past fileA's end offset\nconst re = new RegExp('foo', flags);\nconst text = 'foo foo';\nlet match;\nwhile ((match = re.exec(text)) !== null) {\n\tconsole.log(match[0]);\n}\n",
			wantTyped:      0,
			wantSourceOnly: 0,
		},
		{
			name:           "unshadowed export namespace reports in typed mode and skips conservatively in source-only mode",
			fileA:          "export const other = 1;\n",
			fileB:          "const flags = 'g';\nexport namespace N {\n\texport function run() {\n\t\tconst re = new RegExp('foo', flags);\n\t\tconst text = 'foo';\n\t\tlet match;\n\t\twhile ((match = re.exec(text)) !== null) {\n\t\t\tconsole.log(match[0]);\n\t\t}\n\t}\n}\n",
			wantTyped:      1,
			wantSourceOnly: 0,
		},
	}

	root := fixtures.GetRootDir()
	r := prefer_string_match_all.PreferStringMatchAllRule
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fileA := tspath.ResolvePath(root.Dir, "ns_shadow_a.ts")
			fileB := tspath.ResolvePath(root.Dir, "ns_shadow_b.ts")
			files := map[string]string{fileA: tc.fileA, fileB: tc.fileB}

			fs := hostfs.NewOverlayVFS(root.FS, files)
			compilerProg, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", hostfs.CreateCompilerHost(root.Dir, fs))
			if err != nil {
				t.Fatal(err)
			}
			typedProg := lintprogram.NewFromCompiler(compilerProg)
			sourceOnlyProg, err := lintprogram.NewFromBoundSources(compilerProg, compilerProg.SourceFiles())
			if err != nil {
				t.Fatal(err)
			}

			for _, mode := range []struct {
				name string
				prog *lintprogram.Program
				want int
			}{
				{"typed", typedProg, tc.wantTyped},
				{"sourceOnly", sourceOnlyProg, tc.wantSourceOnly},
			} {
				t.Run(mode.name, func(t *testing.T) {
					var got []rule.RuleDiagnostic
					engine.LintSingleFile(engine.LintSingleFileOptions{
						Program: mode.prog,
						File:    fileB,
						GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{
								Name:     r.Name,
								Severity: rule.SeverityError,
								Run:      func(ctx rule.RuleContext) rule.RuleListeners { return r.Run(ctx, nil) },
							}}
						},
						Consumer: rule.DiagnosticConsumer{
							Demand: rule.EditDemandAll,
							Report: func(d rule.RuleDiagnostic) { got = append(got, d) },
						},
					})
					if len(got) != mode.want {
						t.Fatalf("got %d diagnostics, want %d: %+v", len(got), mode.want, got)
					}
				})
			}
		})
	}
}

func TestPreferStringMatchAllEditDemand(t *testing.T) {
	r := prefer_string_match_all.PreferStringMatchAllRule
	cases := []struct {
		name    string
		code    string
		wantFix bool
	}{
		{
			name:    "fixable loop",
			code:    "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
			wantFix: true,
		},
		{
			name:    "comment-blocked loop",
			code:    "const regexp = /foo/g;\nconst string = 'foo foo';\nlet match; // Keep this\nwhile ((match = regexp.exec(string)) !== null) {}",
			wantFix: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			program, file, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(tc.code, "edit-demand.js", "tsconfig.json")
			if err != nil {
				t.Fatal(err)
			}

			diagnostics := make(map[rule.EditDemand]rule.RuleDiagnostic, 4)
			for _, demand := range []rule.EditDemand{rule.EditDemandNone, rule.EditDemandAutofix, rule.EditDemandSuggestion, rule.EditDemandAll} {
				var got []rule.RuleDiagnostic
				engine.LintSingleFile(engine.LintSingleFileOptions{
					Program: lintprogram.NewFromCompiler(program),
					File:    file.FileName().AsString(),
					GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{
							Name:     r.Name,
							Severity: rule.SeverityError,
							Run:      func(ctx rule.RuleContext) rule.RuleListeners { return r.Run(ctx, nil) },
						}}
					},
					Consumer: rule.DiagnosticConsumer{
						Demand: demand,
						Report: func(d rule.RuleDiagnostic) { got = append(got, d) },
					},
				})
				if len(got) != 1 {
					t.Fatalf("demand %d: got %d diagnostics, want 1", demand, len(got))
				}
				diagnostics[demand] = got[0]
			}

			baseline, all := diagnostics[rule.EditDemandNone], diagnostics[rule.EditDemandAll]
			for demand, diagnostic := range diagnostics {
				if diagnostic.Range != baseline.Range || !reflect.DeepEqual(diagnostic.Message, baseline.Message) ||
					diagnostic.Severity != baseline.Severity || diagnostic.RuleName != baseline.RuleName {
					t.Errorf("demand %d changed diagnostic identity", demand)
				}
				wantFix := tc.wantFix && (demand == rule.EditDemandAutofix || demand == rule.EditDemandAll)
				if (diagnostic.FixesPtr != nil) != wantFix || diagnostic.Suggestions != nil {
					t.Errorf("demand %d produced unexpected edit categories: fixes=%v suggestions=%v", demand, diagnostic.FixesPtr != nil, diagnostic.Suggestions != nil)
				}
				if wantFix && !reflect.DeepEqual(diagnostic.FixesPtr, all.FixesPtr) {
					t.Errorf("demand %d changed fixes", demand)
				}
			}
		})
	}
}

func TestPreferStringMatchAllNilRefsSafe(t *testing.T) {
	r := prefer_string_match_all.PreferStringMatchAllRule
	program, file, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(
		"const regexp = /foo/g;\nconst string = 'foo foo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
		"nil-refs.js",
		"tsconfig.json",
	)
	if err != nil {
		t.Fatal(err)
	}
	_ = program
	listeners := r.Run(rule.RuleContext{SourceFile: file}, nil)
	fn := listeners[ast.KindWhileStatement]
	if fn == nil {
		t.Fatal("expected WhileStatement listener")
	}
	for _, stmt := range file.Statements.Nodes {
		if stmt.Kind == ast.KindWhileStatement {
			fn(stmt)
		}
	}
}
