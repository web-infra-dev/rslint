// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/no-top-level-assignment-in-function.js
package no_top_level_assignment_in_function_test

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_top_level_assignment_in_function"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

const errMessageID = "no-top-level-assignment-in-function"

func expectedMessage(name string) string {
	return "Do not assign to top-level variable `" + name + "` from inside a function."
}

func makeError(name string, line, column, endLine, endColumn int) rule_tester.InvalidTestCaseError {
	return rule_tester.InvalidTestCaseError{
		MessageId: errMessageID,
		Message:   expectedMessage(name),
		Line:      line,
		Column:    column,
		EndLine:   endLine,
		EndColumn: endColumn,
	}
}

func jsValid(code string) rule_tester.ValidTestCase {
	return rule_tester.ValidTestCase{Code: code, FileName: "file.js"}
}

func tsValid(code string) rule_tester.ValidTestCase {
	return rule_tester.ValidTestCase{Code: code, FileName: "file.ts"}
}

func jsInvalid(code string, errors ...rule_tester.InvalidTestCaseError) rule_tester.InvalidTestCase {
	return rule_tester.InvalidTestCase{
		Code:     code,
		FileName: "file.js",
		Errors:   errors,
	}
}

func tsInvalid(code string, errors ...rule_tester.InvalidTestCaseError) rule_tester.InvalidTestCase {
	return rule_tester.InvalidTestCase{
		Code:     code,
		FileName: "file.ts",
		Errors:   errors,
	}
}

func TestNoTopLevelAssignmentInFunctionUpstream(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&no_top_level_assignment_in_function.NoTopLevelAssignmentInFunctionRule,
		[]rule_tester.ValidTestCase{
			jsValid("let cache;\ncache = new Map();"),
			jsValid("let cache;\nfunction build() {\n\treturn cache;\n}"),
			jsValid("const state = {};\nfunction build() {\n\tstate.cache = new Map();\n}"),
			jsValid("function build() {\n\tlet cache;\n\tcache = new Map();\n}"),
			jsValid("function build() {\n\tlet cache;\n\tfunction reset() {\n\t\tcache = new Map();\n\t}\n\treset();\n}"),
			jsValid("if (enabled) {\n\tlet cache;\n\tfunction build() {\n\t\tcache = new Map();\n\t}\n\tbuild();\n}"),
			jsValid("let cache;\nfunction build(cache) {\n\tcache = new Map();\n}"),
			jsValid("import cache from 'cache';\nfunction build() {\n\treturn cache;\n}"),
			jsValid("let cache;\nclass Cache {\n\tstatic {\n\t\tcache = new Map();\n\t}\n}"),
			jsValid("let cache;\nclass Cache {\n\tfield = (cache = new Map());\n}"),
			jsValid("/* global cache:readonly */\nfunction build() {\n\treturn cache;\n}"),
			jsValid("/* global cache:writable */\nfunction build() {\n\tcache = new Map();\n}"),
			tsValid("let cache;\ntype Cache = typeof cache;\nfunction build(value: Cache) {\n\treturn value;\n}"),
		},
		[]rule_tester.InvalidTestCase{
			jsInvalid(
				"let cache;\nfunction build() {\n\tcache = new Map();\n}",
				makeError("cache", 3, 2, 3, 7),
			),
			jsInvalid(
				"let cache;\nconst build = function () {\n\tcache = new Map();\n};",
				makeError("cache", 3, 2, 3, 7),
			),
			jsInvalid(
				"let cache;\nconst build = () => {\n\tcache = new Map();\n};",
				makeError("cache", 3, 2, 3, 7),
			),
			jsInvalid(
				"let cache;\nfunction build() {\n\tfunction reset() {\n\t\tcache = new Map();\n\t}\n\treset();\n}",
				makeError("cache", 4, 3, 4, 8),
			),
			jsInvalid(
				"let cache;\nclass Builder {\n\tbuild() {\n\t\tcache = new Map();\n\t}\n}",
				makeError("cache", 4, 3, 4, 8),
			),
			jsInvalid(
				"let index = 0;\nfunction next() {\n\tindex++;\n}",
				makeError("index", 3, 2, 3, 7),
			),
			jsInvalid(
				"let index = 0;\nfunction next() {\n\t--index;\n}",
				makeError("index", 3, 4, 3, 9),
			),
			jsInvalid(
				"let count = 0;\nfunction increment() {\n\tcount += 1;\n}",
				makeError("count", 3, 2, 3, 7),
			),
			jsInvalid(
				"let cache;\nfunction build(value) {\n\tcache ||= value;\n}",
				makeError("cache", 3, 2, 3, 7),
			),
			jsInvalid(
				"let cache;\nfunction build(value) {\n\tcache ??= value;\n}",
				makeError("cache", 3, 2, 3, 7),
			),
			jsInvalid(
				"function cache() {}\nfunction build() {\n\tcache = undefined;\n}",
				makeError("cache", 3, 2, 3, 7),
			),
			jsInvalid(
				"import cache from 'cache';\nfunction build() {\n\tcache = new Map();\n}",
				makeError("cache", 3, 2, 3, 7),
			),
			jsInvalid(
				"if (enabled) {\n\tvar cache;\n}\nfunction build() {\n\tcache = new Map();\n}",
				makeError("cache", 5, 2, 5, 7),
			),
			jsInvalid(
				"let cache;\nclass Cache {\n\tfield = () => {\n\t\tcache = new Map();\n\t};\n}",
				makeError("cache", 4, 3, 4, 8),
			),
			jsInvalid(
				"let cache;\nfunction build(object) {\n\t({cache} = object);\n}",
				makeError("cache", 3, 4, 3, 9),
			),
			jsInvalid(
				"let cache;\nfunction build(array) {\n\t[cache] = array;\n}",
				makeError("cache", 3, 3, 3, 8),
			),
			jsInvalid(
				"let key;\nfunction build(object) {\n\tfor (key in object) {\n\t\tconsole.log(key);\n\t}\n}",
				makeError("key", 3, 7, 3, 10),
			),
			jsInvalid(
				"let value;\nfunction build(values) {\n\tfor (value of values) {\n\t\tconsole.log(value);\n\t}\n}",
				makeError("value", 3, 7, 3, 12),
			),
			tsInvalid(
				"let cache;\nfunction build(value: typeof cache) {\n\tcache = value;\n}",
				makeError("cache", 3, 2, 3, 7),
			),
		},
	)
}
