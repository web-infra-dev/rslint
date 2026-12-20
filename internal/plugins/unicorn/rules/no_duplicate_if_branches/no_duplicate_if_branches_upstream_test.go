// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/no-duplicate-if-branches.js
// Positions and messages follow test/snapshots/no-duplicate-if-branches.js.snapshot.
package no_duplicate_if_branches_test

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_duplicate_if_branches"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

const errMessageID = "no-duplicate-if-branches"

func makeError(prevLine string, line, column, endLine, endColumn int) rule_tester.InvalidTestCaseError {
	return rule_tester.InvalidTestCaseError{
		MessageId: errMessageID,
		Message:   "This branch has the same body as the branch on line " + prevLine + ".",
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

func TestNoDuplicateIfBranchesUpstream(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&no_duplicate_if_branches.NoDuplicateIfBranchesRule,
		[]rule_tester.ValidTestCase{
			jsValid("if (a) { callback = () => { return\n42; }; } else { callback = () => { return 42; }; }"),
			jsValid("if (foo) {\n\tbar();\n} else {\n\tbaz();\n}"),
			jsValid("if (foo) {\n\tbar();\n}"),
			jsValid("if (foo) {\n} else {\n}"),
			jsValid("if (foo) {\n\t;\n} else {\n\t;\n}"),
			jsValid("if (foo) {\n} else {\n\t;\n}"),
			jsValid("if (foo) {\n\t// TODO\n} else {\n\t// TODO\n}"),
			jsValid("if (foo) {\n\tbar();\n} else if (baz) {\n\tqux();\n} else {\n\tquux();\n}"),
			jsValid("if (foo) {\n\tbar();\n} else if (baz) {\n\tbar(1);\n}"),
			jsValid("if (format === 'json') {\n\tparseJson();\n} else if (format === 'yaml') {\n\tparseYaml();\n} else {\n\tparseJson();\n}"),
			jsValid("if (foo) {\n\tfoo.bar();\n} else {\n\tfoo['bar']();\n}"),
			jsValid("class Unicorn {\n\t#value;\n\n\tmethod() {\n\t\tif (foo) {\n\t\t\tthis.#value;\n\t\t} else {\n\t\t\tthis.value;\n\t\t}\n\t}\n}"),
			jsValid("if (foo) {\n\tconst value = 'unicorn';\n} else {\n\tconst value = \"unicorn\";\n}"),
			jsValid("if (foo) {\n\ta++;\n\tb;\n} else {\n\ta;\n\t++b;\n}"),
			jsValid("if (foo) {\n\tif (bar) {\n\t\tbaz();\n\t}\n} else if (qux) {\n\tbaz();\n}"),
			jsValid("function unicorn() {\n\tif (foo) {\n\t\treturn;\n\t}\n\n\tif (bar) {\n\t\treturn;\n\t}\n}"),
		},
		[]rule_tester.InvalidTestCase{
			jsInvalid(
				"if (isAdmin) {\n\tshowDashboard();\n\tloadStats();\n} else {\n\tshowDashboard();\n\tloadStats();\n}",
				makeError("1", 4, 8, 7, 2),
			),
			jsInvalid(
				"if (foo) {\n\tbar();\n} else if (baz) {\n\tbar();\n}",
				makeError("1", 3, 17, 5, 2),
			),
			jsInvalid(
				"if (foo) {\n\tbar();\n} else if (baz) {\n\tbar();\n} else {\n\tbar();\n}",
				makeError("1", 3, 17, 5, 2),
				makeError("3", 5, 8, 7, 2),
			),
			jsInvalid(
				"if (foo) {\n\tbar();\n} else if (baz) {\n\tqux();\n} else {\n\tqux();\n}",
				makeError("3", 5, 8, 7, 2),
			),
			jsInvalid(
				"function unicorn() {\n\tif (foo)\n\t\treturn bar();\n\telse\n\t\treturn bar();\n}",
				makeError("3", 5, 3, 5, 16),
			),
			jsInvalid(
				"if (foo)\n\tbar();\nelse {\n\tbar();\n}",
				makeError("2", 3, 6, 5, 2),
			),
			jsInvalid(
				"if (foo)\n\tbar();\nelse\n\tbar()",
				makeError("2", 4, 2, 4, 7),
			),
			jsInvalid(
				"if (foo) {\n\t// Comment does not make the branch different.\n\tbar();\n} else {\n\tbar();\n}",
				makeError("1", 4, 8, 6, 2),
			),
			jsInvalid(
				"if (foo) {\n\tbar(\n\t\tbaz\n\t);\n} else {\n\tbar(baz);\n}",
				makeError("1", 5, 8, 7, 2),
			),
			jsInvalid(
				"function unicorn() {\n\tif (foo) {\n\t\treturn bar();\n\t} else {\n\t\treturn bar()\n\t}\n}",
				makeError("2", 4, 9, 6, 3),
			),
			jsInvalid(
				"function unicorn() {\n\tif (foo) {\n\t\tdo {\n\t\t\tbar();\n\t\t} while (baz);\n\t} else {\n\t\tdo {\n\t\t\tbar();\n\t\t} while (baz)\n\t}\n}",
				makeError("2", 6, 9, 10, 3),
			),
			tsInvalid(
				"if (foo) {\n\tconst bar = value as string;\n\tbaz(bar);\n} else {\n\tconst bar = value as string;\n\tbaz(bar);\n}",
				makeError("1", 4, 8, 7, 2),
			),
			tsInvalid(
				"if (foo) {\n\tconst bar = value satisfies string;\n\tbaz(bar!);\n} else {\n\tconst bar = value satisfies string;\n\tbaz(bar!);\n}",
				makeError("1", 4, 8, 7, 2),
			),
			jsInvalid(
				"if (foo) {\n\tbar();\n\t;\n} else {\n\tbar();\n}",
				makeError("1", 4, 8, 6, 2),
			),
		},
	)
}
