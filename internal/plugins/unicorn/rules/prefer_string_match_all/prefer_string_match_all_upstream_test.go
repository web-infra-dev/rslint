// cspell:ignore foofoo
// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/prefer-string-match-all.js
package prefer_string_match_all_test

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_string_match_all"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

const expectedMessage = "Prefer `String#matchAll()` over a `RegExp#exec()` loop."

func expectedError(line, column, endLine, endColumn int) rule_tester.InvalidTestCaseError {
	return rule_tester.InvalidTestCaseError{
		MessageId: "prefer-string-match-all",
		Message:   expectedMessage,
		Line:      line,
		Column:    column,
		EndLine:   endLine,
		EndColumn: endColumn,
	}
}

func TestPreferStringMatchAllUpstream(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&prefer_string_match_all.PreferStringMatchAllRule,
		[]rule_tester.ValidTestCase{
			// No previous declaration
			{Code: `while ((match = regexp.exec(string)) !== null) {}`, FileName: "file.js"},

			// Not `let match;`
			{
				Code:     "var match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "let match = undefined;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "let match, other;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},

			// Non-global or unknown regexp
			{
				Code:     "const regexp = /foo/;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/y;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp('foo', flags);\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const options = {flags: 'g'};\nObject.defineProperty(options, 'flags', {get() { return ''; }});\nconst regexp = new RegExp('foo', options.flags);\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const options = {flags: 'g'};\nObject.defineProperty(options, 'flags', {get() { return ''; }});\nconst flags = options.flags;\nconst regexp = new RegExp('foo', flags);\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const object = {value: 'foo'};\nObject.defineProperty(object, 'value', {get() { return {toString() { return 'bar'; }}; }});\nconst regexp = /foo/g;\nconst string = object.value;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /(?:)/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /^/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = new RegExp('', 'g');\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /(?=foo)/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /(?<=foo)/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /[\\q{}]/gv;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /[\\q{a|}]/gv;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /[\\q{a}]/gv;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /[[\\q{}]--[a]]/gv;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\n\nfunction run() {\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {\n\t\treturn match.index;\n\t}\n}",
				FileName: "file.js",
			},
			{
				Code:     "let match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "let match;\nwhile ((match = /foo/g.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
			},

			// Unsupported `exec()` shapes
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp?.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp[exec](string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(...[string])) !== null) {}",
				FileName: "file.js",
			},

			// Behavior-sensitive cases
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}\nconsole.log(match);",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tmatch = nextMatch;\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tcallbacks.push(() => match);\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(regexp);\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}\nconsole.log(regexp);",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(regexp.lastIndex);\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(getString())) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = getRegexp();\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const alias = /foo/g;\nconst regexp = alias;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(alias.lastIndex);\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nconst alias = regexp;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(foo || bar)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(object.string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(object?.string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nlet string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tstring = '';\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tcallbacks.push(class {\n\t\tvalue = match.index;\n\t});\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst value = 123_123;\nlet match;\nwhile ((match = regexp.exec(value)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = maybeNumber();\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "var regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(globalThis.regexp.lastIndex);\n}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(123_123)) !== null) {}",
				FileName: "file.js",
			},
			{
				Code:     "const regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec('foofoo')) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
			},
			{
				Code:     "const string = 'foofoo';\nconst match = string.match(/foo/g);",
				FileName: "file.js",
			},

			// Not a matching condition
			{
				Code:     "const regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(string)) === null) {}",
				FileName: "file.js",
			},
			// Labeled loop
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nloop: while ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			// Undeclared string
			{
				Code:     "const regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			// String from a potentially mutable member
			{
				Code:     "const regexp = /foo/g;\nconst object = {text: 'foofoo'};\nconst string = object.text;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			// Redeclared regexp
			{
				Code:     "var regexp = /foo/g;\nvar regexp = /bar/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
			// Backreference can match an empty string
			{
				Code:     "const regexp = /(a)|\\1/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foofoo';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile (null !== (match = regexp.exec(string))) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foofoo';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) != null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foofoo';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile (null != (match = regexp.exec(string))) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foofoo';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile (match = regexp.exec(string)) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foofoo';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			{
				Code:     "const regexp = new RegExp('foo', 'g');\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = new RegExp('foo', 'g');\nconst string = 'foofoo';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			{
				Code:     "const regexp = new RegExp('foo', 'gi');\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = new RegExp('foo', 'gi');\nconst string = 'foofoo';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			{
				Code:     "const regexp = /(a+)+b/g;\nconst string = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaa';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /(a+)+b/g;\nconst string = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaa';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			{
				Code:     "const regexp = /foo|bar/g;\nconst string = 'foobar';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo|bar/g;\nconst string = 'foobar';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			{
				Code:     "const regexp = /[a-z]+/g;\nconst string = 'foo bar';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /[a-z]+/g;\nconst string = 'foo bar';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			// A property escape with the `v` flag
			{
				Code:     "const regexp = /\\p{L}+/gv;\nconst string = 'foo bar';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /\\p{L}+/gv;\nconst string = 'foo bar';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			// ES2025 inline modifier group: upstream skips because its regex parser
			// does not support inline modifiers; rslint analyzes them directly.
			{
				Code:     "const regexp = new RegExp('(?i:foo)', 'g');\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Output:   []string{"const regexp = new RegExp('(?i:foo)', 'g');\nconst string = 'foofoo';\nfor (const match of string.matchAll(regexp)) {}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			// TypeScript
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match: RegExpExecArray | null;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
				FileName: "file.ts",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foofoo';\nfor (const match of string.matchAll(regexp)) {\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 6, 2)},
			},
			// Comments in replaced ranges
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match; // Keep this\nwhile ((match = regexp.exec(string)) !== null) {}",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 50)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== /* keep */ null) {}",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 4, 61)},
			},
			{
				Code:     "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\t// Keep this body comment.\n\tconsole.log(match);\n}",
				FileName: "file.js",
				Output:   []string{"const regexp = /foo/g;\nconst string = 'foofoo';\nfor (const match of string.matchAll(regexp)) {\n\t// Keep this body comment.\n\tconsole.log(match);\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(4, 1, 7, 2)},
			},
		},
	)
}
