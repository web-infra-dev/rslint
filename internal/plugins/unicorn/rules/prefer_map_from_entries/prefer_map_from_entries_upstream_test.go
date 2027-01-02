// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/prefer-map-from-entries.js
package prefer_map_from_entries_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_map_from_entries"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

const (
	messageID           = "prefer-map-from-entries"
	messageText         = "Prefer `new Map()` over `Object.fromEntries()` when using the result as a map."
	messageIDSuggestion = "prefer-map-from-entries/suggestion"
	suggestionText      = "Convert the object to a `Map`."
)

func expectedError(line, column, endLine, endColumn int, suggestions ...rule_tester.InvalidTestCaseSuggestion) rule_tester.InvalidTestCaseError {
	return rule_tester.InvalidTestCaseError{
		MessageId:   messageID,
		Message:     messageText,
		Line:        line,
		Column:      column,
		EndLine:     endLine,
		EndColumn:   endColumn,
		Suggestions: suggestions,
	}
}

func expectedSuggestion(output string) rule_tester.InvalidTestCaseSuggestion {
	return rule_tester.InvalidTestCaseSuggestion{
		MessageId: messageIDSuggestion,
		Output:    output,
	}
}

func TestPreferMapFromEntriesUpstream(t *testing.T) {
	r := prefer_map_from_entries.PreferMapFromEntriesRule

	valid := []rule_tester.ValidTestCase{
		// Direct eval in scope
		{Code: `const lookup = Object.fromEntries([["a", 1]]); const value = lookup.a; [value, eval("lookup.a")];`, FileName: "file.js"},
		{Code: `const lookup = Object.fromEntries([["a", 1]]); const value = lookup.a; function read() { return eval("lookup.a"); }`, FileName: "file.js"},

		// Computed keys with tagged calls or spreads must keep their evaluation
		{Code: "const object = Object.fromEntries([[\"foo\", 1]]); object[(key`value`, \"foo\")];", FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["foo", 1]]); object[([...items], "foo")] = 2;`, FileName: "file.js"},
		{Code: "const object = Object.fromEntries([[\"foo\", 1]]); delete object[(key`value`, \"foo\")];", FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["foo", 1]]); object[([...items], "f") + "oo"];`, FileName: "file.js"},
		{Code: "const object = Object.fromEntries([[\"foo\", 1]]); object[((key`value`, \"foo\") as string)];", FileName: "file.ts"},

		// Snapshot valid cases
		{Code: `const object = {foo: 1}; if (object.foo) {}`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(entries);`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(entries); object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([[1, value]]); object["1"];`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["1", value]]); object["1"];`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([["2", "b"], ["1", "a"]]); Object.keys(object);`, FileName: "file.js"},
		{Code: `let object = Object.fromEntries(Object.entries(source)); object.foo;`, FileName: "file.js"},
		{Code: `const {object} = Object.fromEntries(Object.entries(source)); object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object[key];`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object[0];`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object["1"];`, FileName: "file.js"},
		// The maximum array index (2**32 - 2) is still an index, not a key
		{Code: `const object = Object.fromEntries([["4294967294", value]]); object["4294967294"];`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object["1"] = value; Object.keys(object);`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object.constructor;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object.toString;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object.__proto__;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); key in object;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); Reflect.has(object, key);`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); foo(object);`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object.foo; foo(object);`, FileName: "file.js"},
		{Code: `function foo() { const object = Object.fromEntries(Object.entries(source)); return object; }`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); ({...object});`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); [...object];`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); foo(...object);`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); const {foo} = object;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); ({foo: object.bar} = source);`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); [object.foo] = source;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object.foo();`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); new object.foo();`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); new object.foo.bar();`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); new (object.foo).bar();`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); new object["foo"].bar();`, FileName: "file.js"},
		{Code: "const object = Object.fromEntries(Object.entries(source)); object.foo`tag`;", FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); for (object.foo in source) {}`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object.foo += 1;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object.foo++;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object?.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); Object.hasOwn(object, object.foo);`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object.foo = object.bar;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); const deleted = delete object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); Object.hasOwn(object, key);`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(...entries); object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(entries, extra); object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries?.(entries); object.foo;`, FileName: "file.js"},
		{Code: `const object = Object?.fromEntries(entries); object.foo;`, FileName: "file.js"},
		{Code: `const object = NotObject.fromEntries(entries); object.foo;`, FileName: "file.js"},
		{Code: `export const object = Object.fromEntries(Object.entries(source)); object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); export {object}; object.foo;`, FileName: "file.js"},
		{Code: `const Object = {fromEntries: entries => ({})}; const object = Object.fromEntries([["foo", value]]); object.foo;`, FileName: "file.js"},
		{Code: `const Map = function () {}; const object = Object.fromEntries([["foo", value]]); object.foo;`, FileName: "file.js"},
		{Code: `const object: Record<string, unknown> = Object.fromEntries(Object.entries(source)); object.foo;`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries<string, unknown>(Object.entries(source)); object.foo;`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object.foo!;`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object.foo!();`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object.foo!++;`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); new object.foo!.bar();`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); (object.foo as string);`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); (object.foo satisfies string);`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object.foo<string>();`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); new (object.foo).bar!.baz();`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); new ((object.foo).bar as Constructor).baz();`, FileName: "file.ts"},
		{Code: `const object = Object.fromEntries([entry]); object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries([, ["foo", value]]); object.foo;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); object.foo?.bar;`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); Object.hasOwn(source, object);`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); Object.hasOwn(object);`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); Object.hasOwn(object, ...keys);`, FileName: "file.js"},
		{Code: `const object = Object.fromEntries(Object.entries(source)); Object.keys(object, extra);`, FileName: "file.js"},
		{Code: `class Foo { #foo; bar() { const object = Object.fromEntries(Object.entries(source)); object.#foo; } }`, FileName: "file.js"},
		// The type and the value share one variable
		{Code: `const object = Object.fromEntries(Object.entries(source)); type object = string; object.foo;`, FileName: "file.ts"},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Direct eval in sibling function does not block conversion
		{
			Code:     `function readElsewhere() { eval("unrelated"); } function read() { const lookup = Object.fromEntries([["a", 1]]); return lookup.a; }`,
			FileName: "file.js",
			Output:   []string{`function readElsewhere() { eval("unrelated"); } function read() { const lookup = new Map([["a", 1]]); return lookup.get('a'); }`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 82, 1, 112)},
		},
		// @ts-check and JSDoc @type produce suggestions
		{
			Code:     "// @ts-check\nconst lookup = Object.fromEntries([[\"a\", 1]]);\n/** @type {number} */\nconst number = lookup.a;",
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				expectedError(2, 16, 2, 46, expectedSuggestion("// @ts-check\nconst lookup = new Map([[\"a\", 1]]);\n/** @type {number} */\nconst number = lookup.get('a');")),
			},
		},
		{
			Code:     "const lookup = Object.fromEntries([[\"a\", 1]]);\n/** @type {number} */\nconst number = lookup.a;",
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				expectedError(1, 16, 1, 46, expectedSuggestion("const lookup = new Map([[\"a\", 1]]);\n/** @type {number} */\nconst number = lookup.get('a');")),
			},
		},
		// TypeScript produces suggestions, and suppresses suggestions when comments would be removed
		{
			Code:     `const lookup = Object.fromEntries(Object.entries({foo: 1})); const number: number = lookup.foo;`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				expectedError(1, 16, 1, 60, expectedSuggestion(`const lookup = new Map(Object.entries({foo: 1})); const number: number = lookup.get('foo');`)),
			},
		},
		{
			Code:     `const lookup = Object.fromEntries(Object.entries({foo: 1})); const number: number = lookup /* keep */ .foo;`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 60)},
		},

		// Snapshot invalid cases
		{
			Code:     `const object = Object.fromEntries([["foo", value]]); object.foo;`,
			FileName: "file.js",
			Output:   []string{`const object = new Map([["foo", value]]); object.get('foo');`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 52)},
		},
		// A hex string is not a canonical array index, so it's a real key
		{
			Code:     `const object = Object.fromEntries([["0x1", value]]); object["0x1"];`,
			FileName: "file.js",
			Output:   []string{`const object = new Map([["0x1", value]]); object.get('0x1');`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 52)},
		},
		// One past the maximum array index (2**32 - 1) is a real key
		{
			Code:     `const object = Object.fromEntries([["4294967295", value]]); object["4294967295"];`,
			FileName: "file.js",
			Output:   []string{`const object = new Map([["4294967295", value]]); object.get('4294967295');`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 59)},
		},
		// Parenthesized Object.entries argument
		{
			Code:     `const object = Object.fromEntries((Object.entries(source))); object.foo;`,
			FileName: "file.js",
			Output:   []string{`const object = new Map((Object.entries(source))); object.get('foo');`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 60)},
		},
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); object["foo"];`,
			FileName: "file.js",
			Output:   []string{`const object = new Map(Object.entries(source)); object.get('foo');`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     "const object = Object.fromEntries(Object.entries(source)); object[`foo`];",
			FileName: "file.js",
			Output:   []string{`const object = new Map(Object.entries(source)); object.get('foo');`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); if (object.foo) {}`,
			FileName: "file.js",
			Output:   []string{`const object = new Map(Object.entries(source)); if (object.get('foo')) {}`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); Object.hasOwn(object, "foo");`,
			FileName: "file.js",
			Output:   []string{`const object = new Map(Object.entries(source)); object.has('foo');`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     "const object = Object.fromEntries(Object.entries(source)); Object.hasOwn(object, `foo`);",
			FileName: "file.js",
			Output:   []string{`const object = new Map(Object.entries(source)); object.has('foo');`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); object.foo = value;`,
			FileName: "file.js",
			Output:   []string{`const object = new Map(Object.entries(source)); object.set('foo', value);`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); object.foo = (bar, baz);`,
			FileName: "file.js",
			Output:   []string{`const object = new Map(Object.entries(source)); object.set('foo', (bar, baz));`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); object["foo"] = value;`,
			FileName: "file.js",
			Output:   []string{`const object = new Map(Object.entries(source)); object.set('foo', value);`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); new (foo(object.bar))();`,
			FileName: "file.js",
			Output:   []string{`const object = new Map(Object.entries(source)); new (foo(object.get('bar')))();`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); object.foo;`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				expectedError(1, 16, 1, 58, expectedSuggestion(`const object = new Map(Object.entries(source)); object.get('foo');`)),
			},
		},
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); delete object.foo;`,
			FileName: "file.js",
			Output:   []string{`const object = new Map(Object.entries(source)); object.delete('foo');`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); delete object["foo"];`,
			FileName: "file.js",
			Output:   []string{`const object = new Map(Object.entries(source)); object.delete('foo');`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); Object.keys(object);`,
			FileName: "file.js",
			Output:   []string{`const object = new Map(Object.entries(source)); [...object.keys()];`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); Object.values(object);`,
			FileName: "file.js",
			Output:   []string{`const object = new Map(Object.entries(source)); [...object.values()];`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); Object.entries(object);`,
			FileName: "file.js",
			Output:   []string{`const object = new Map(Object.entries(source)); [...object.entries()];`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     `function getKeys() { const object = Object.fromEntries(Object.entries(source)); return Object.keys(object); }`,
			FileName: "file.js",
			Output:   []string{`function getKeys() { const object = new Map(Object.entries(source)); return [...object.keys()]; }`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 37, 1, 79)},
		},
		{
			Code:     `function throwKeys() { const object = Object.fromEntries(Object.entries(source)); throw Object.keys(object); }`,
			FileName: "file.js",
			Output:   []string{`function throwKeys() { const object = new Map(Object.entries(source)); throw [...object.keys()]; }`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 39, 1, 81)},
		},
		{
			Code:     "const object = Object.fromEntries(Object.entries(source))\nObject.keys(object);",
			FileName: "file.js",
			Output:   []string{"const object = new Map(Object.entries(source))\n;[...object.keys()];"},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     "const object = Object.fromEntries(Object.entries(source))\nfoo\nObject.keys(object).join();",
			FileName: "file.js",
			Output:   []string{"const object = new Map(Object.entries(source))\nfoo\n;[...object.keys()].join();"},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     "const object = Object.fromEntries(Object.entries(source));\nif (Object.hasOwn(object, 'foo')) {\n\tconsole.log(object.foo);\n}\nobject.bar = value;\ndelete object.baz;\nconst keys = Object.keys(object);",
			FileName: "file.js",
			Output:   []string{"const object = new Map(Object.entries(source));\nif (object.has('foo')) {\n\tconsole.log(object.get('foo'));\n}\nobject.set('bar', value);\nobject.delete('baz');\nconst keys = [...object.keys()];"},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     "const object = (Object.fromEntries(\n\t/* Keep entries. */ [['foo', value]],\n));\nconsole.log(object.foo);",
			FileName: "file.js",
			Output:   []string{"const object = (new Map(\n\t/* Keep entries. */ [['foo', value]],\n));\nconsole.log(object.get('foo'));"},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 17, 3, 2)},
		},
		// A keyword directly before the receiver must not merge into the identifier
		{
			Code:     "function f() {\n\tconst object = Object.fromEntries(Object.entries(source));\n\treturn(object).foo;\n}",
			FileName: "file.js",
			Output:   []string{"function f() {\n\tconst object = new Map(Object.entries(source));\n\treturn(object).get('foo');\n}"},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(2, 17, 2, 59)},
		},
		{
			Code:     "function f() {\n\tconst object = Object.fromEntries(Object.entries(source));\n\tdelete(object).foo;\n}",
			FileName: "file.js",
			Output:   []string{"function f() {\n\tconst object = new Map(Object.entries(source));\n\t(object).delete('foo');\n}"},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(2, 17, 2, 59)},
		},
		{
			Code:     "function f() {\n\tconst object = Object.fromEntries(Object.entries(source));\n\t(object).foo = 1;\n}",
			FileName: "file.js",
			Output:   []string{"function f() {\n\tconst object = new Map(Object.entries(source));\n\t(object).set('foo', 1);\n}"},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(2, 17, 2, 59)},
		},
		// The replacement starts with `(`, so it must not continue the previous line
		{
			Code:     "function f() {\n\tconst object = Object.fromEntries(Object.entries(source));\n\tfoo()\n\tdelete(object).foo\n}",
			FileName: "file.js",
			Output:   []string{"function f() {\n\tconst object = new Map(Object.entries(source));\n\tfoo()\n\t;(object).delete('foo')\n}"},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(2, 17, 2, 59)},
		},
		// Parentheses around a call argument are not needed in the replacement, and would continue the previous line
		{
			Code:     "function f() {\n\tconst object = Object.fromEntries(Object.entries(source));\n\tfoo()\n\tObject.hasOwn((object), 'foo') && bar();\n}",
			FileName: "file.js",
			Output:   []string{"function f() {\n\tconst object = new Map(Object.entries(source));\n\tfoo()\n\tobject.has('foo') && bar();\n}"},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(2, 17, 2, 59)},
		},
		// Constant computed keys
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); object["f" + "oo"];`,
			FileName: "file.js",
			Output:   []string{`const object = new Map(Object.entries(source)); object.get('foo');`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); object["foo" as const];`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				expectedError(1, 16, 1, 58, expectedSuggestion(`const object = new Map(Object.entries(source)); object.get('foo');`)),
			},
		},

		// Comment-suppressed cases
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); Object.keys(/* comment */ object);`,
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); object /* comment */ .foo;`,
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     `const object = Object /* comment */ .fromEntries(Object.entries(source)); object.foo;`,
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 73)},
		},
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); object.foo /* comment */ = value;`,
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     `const object = Object.fromEntries(Object.entries(source)); delete /* comment */ object.foo;`,
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},
		{
			Code:     "const object = Object.fromEntries(Object.entries(source));\nobject.foo;\nobject /* keep */ .bar;\nObject.keys(object);",
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 58)},
		},

		// Parenthesized callee
		{
			Code:     `const keyMap = (Object.fromEntries)([["key", value]]); keyMap.key;`,
			FileName: "file.js",
			Output:   []string{`const keyMap = new Map([["key", value]]); keyMap.get('key');`},
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 54)},
		},
		{
			Code:     `const keyMap = (/* keep */ Object.fromEntries)([["key", value]]); keyMap.key;`,
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 65)},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &r, valid, invalid)
}

func TestPreferMapFromEntriesUpstreamCheckedJS(t *testing.T) {
	const code = `const lookup = Object.fromEntries([["a", 1]]); lookup.a;`
	tmpDir := t.TempDir()
	filePath := tspath.NormalizePath(filepath.Join(tmpDir, "checked.js"))
	if err := os.WriteFile(filePath, []byte(code), 0o644); err != nil {
		t.Fatal(err)
	}
	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	host := hostfs.CreateCompilerHost(tmpDir, fs)
	compilerProgram, err := hostfs.CreateProgramFromOptionsLenient(true, &core.CompilerOptions{
		AllowJs: core.TSTrue,
		CheckJs: core.TSTrue,
		NoEmit:  core.TSTrue,
		NoLib:   core.TSTrue,
	}, []string{filePath}, host)
	if err != nil {
		t.Fatal(err)
	}

	r := prefer_map_from_entries.PreferMapFromEntriesRule
	var diagnostics []rule.RuleDiagnostic
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program: lintprogram.NewFromCompiler(compilerProgram),
		File:    filePath,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     r.Name,
				Severity: rule.SeverityError,
				Run:      func(ctx rule.RuleContext) rule.RuleListeners { return r.Run(ctx, nil) },
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAll,
			Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
		},
	})

	if len(diagnostics) != 1 {
		t.Fatalf("got %d diagnostics, want 1", len(diagnostics))
	}
	if len(diagnostics[0].Fixes()) != 0 {
		t.Fatalf("expected suggestion instead of autofix for checkJs file, got fixes: %+v", diagnostics[0].Fixes())
	}
	if diagnostics[0].Suggestions == nil || len(*diagnostics[0].Suggestions) != 1 {
		t.Fatalf("expected 1 suggestion, got: %+v", diagnostics[0].Suggestions)
	}
	suggestion := (*diagnostics[0].Suggestions)[0]
	if suggestion.Message.Id != messageIDSuggestion || suggestion.Message.Description != suggestionText {
		t.Fatalf("unexpected suggestion message: %+v", suggestion.Message)
	}
	got, _, _ := engine.ApplyRuleFixes(code, []rule.RuleSuggestion{suggestion})
	const want = `const lookup = new Map([["a", 1]]); lookup.get('a');`
	if got != want {
		t.Fatalf("suggestion output = %q, want %q", got, want)
	}
}
