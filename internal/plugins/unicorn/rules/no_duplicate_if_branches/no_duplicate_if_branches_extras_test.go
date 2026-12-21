package no_duplicate_if_branches_test

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_duplicate_if_branches"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func jsxValid(code string) rule_tester.ValidTestCase {
	return rule_tester.ValidTestCase{Code: code, FileName: "file.jsx"}
}

func tsxValid(code string) rule_tester.ValidTestCase {
	return rule_tester.ValidTestCase{Code: code, FileName: "file.tsx"}
}

func jsxInvalid(code string, errors ...rule_tester.InvalidTestCaseError) rule_tester.InvalidTestCase {
	return rule_tester.InvalidTestCase{
		Code:     code,
		FileName: "file.jsx",
		Errors:   errors,
	}
}

func tsxInvalid(code string, errors ...rule_tester.InvalidTestCaseError) rule_tester.InvalidTestCase {
	return rule_tester.InvalidTestCase{
		Code:     code,
		FileName: "file.tsx",
		Errors:   errors,
	}
}

func TestNoDuplicateIfBranchesExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&no_duplicate_if_branches.NoDuplicateIfBranchesRule,
		[]rule_tester.ValidTestCase{
			// Single-statement empty branches and empty middle branches separating non-adjacent duplicates.
			jsValid("if (foo) ; else ;"),
			jsValid("if (foo) ; else {}"),
			jsValid("if (foo) bar(); else if (baz) ; else bar();"),
			jsValid("if (foo) bar(); else if (baz) {} else bar();"),
			jsValid("if (foo) { bar(); } else { ; }"),
			jsValid("if (foo) { ; } else { bar(); }"),
			// JSDoc-only branches in JS files are comments and remain empty.
			jsValid("if (foo) {\n\t/** @typedef {number} Bar */\n} else {\n\t/** @typedef {number} Bar */\n}"),
			// Nested block vs empty block.
			jsValid("if (foo) { {} } else {}"),
			// Empty statement inside nested block is NOT ignored (only direct branch body ignores them).
			jsValid("if (foo) {\n\t{\n\t\tbar();\n\t\t;\n\t}\n} else {\n\t{\n\t\tbar();\n\t}\n}"),
			// Trailing semicolon inside nested block is NOT stripped (outer statement ends with `}`).
			jsValid("if (foo) {\n\t{ bar(); }\n} else {\n\t{ bar() }\n}"),
			// Internal semicolon in nested if-else is NOT stripped.
			jsValid("if (foo) {\n\tif (x) bar(); else baz();\n} else {\n\tif (x) bar()\n\telse baz();\n}"),
			// Empty class element semicolon differs from empty class body.
			jsValid("if (foo) {\n\tclass C { ; }\n} else {\n\tclass C {}\n}"),
			// ASI structural differences with identical token streams (from upstream is-same-statement unit tests + extras).
			jsValid("if (a) callback = function () { return\n42; }; else callback = function () { return 42; };"),
			jsValid("if (a) callback = function* () { yield\n42; }; else callback = function* () { yield 42; };"),
			jsValid("if (a) callback = () => { left\n++right; }; else callback = () => { left++\nright; };"),
			jsValid("if (a) callback = () => { return /*\n*/ 42; }; else callback = () => { return /* */ 42; };"),
			jsValid("if (a) callback = () => { return\r\n42; }; else callback = () => { return 42; };"),
			jsValid("if (a) callback = () => { return\u2028 42; }; else callback = () => { return 42; };"),
			jsValid("if (a) {\n\tloop: while (x) { break\n\tloop; }\n} else {\n\tloop: while (x) { break loop; }\n}"),
			jsValid("if (a) {\n\tclass C { async\n\tx() {} }\n} else {\n\tclass C { async x() {} }\n}"),
			jsValid("if (a) {\n\tasync\n\tfunction f() {}\n} else {\n\tasync function f() {}\n}"),
			jsValid("if (a) {\n\tasync\n\tx => x;\n} else {\n\tasync x => x;\n}"),
			tsValid("if (a) {\n\tclass C { accessor\n\tx = 1; }\n} else {\n\tclass C { accessor x = 1; }\n}"),
			// Token-level distinctions: literal spellings, parentheses, trailing commas, declaration kinds, for-loop slots.
			jsValid("if (foo) {\n\tbar(0x1);\n} else {\n\tbar(1);\n}"),
			jsValid("if (foo) {\n\tbar(1_000);\n} else {\n\tbar(1000);\n}"),
			jsValid("if (foo) {\n\tbar(1n);\n} else {\n\tbar(0x1n);\n}"),
			jsValid("if (foo) {\n\t(bar());\n} else {\n\tbar();\n}"),
			jsValid("if (foo) {\n\tconst x = /** @type {string} */ (y);\n} else {\n\tconst x = y;\n}"),
			jsValid("if (foo) {\n\tbar(a,);\n} else {\n\tbar(a);\n}"),
			jsValid("if (foo) {\n\tlet x = 1;\n} else {\n\tconst x = 1;\n}"),
			jsValid("if (foo) {\n\tfor (; a; b) {}\n} else {\n\tfor (a; ; b) {}\n}"),
			jsValid("if (foo) {\n\tif (x) ;\n} else {\n\tif (x) {}\n}"),
			jsValid("if (foo) {\n\tconst s = `a\r\nb`;\n} else {\n\tconst s = `a\nb`;\n}"),
			// TypeScript-specific token and type differences.
			tsValid("if (foo) {\n\tconst x: string = y;\n} else {\n\tconst x: number = y;\n}"),
			tsValid("if (foo) {\n\tconst x = value as string;\n} else {\n\tconst x = value as number;\n}"),
			tsValid("if (foo) {\n\tconst fn = <T,>(x: T) => x;\n} else {\n\tconst fn = <T>(x: T) => x;\n}"),
			tsValid("if (foo) {\n\ttype T = { a: number; };\n} else {\n\ttype T = { a: number };\n}"),
			tsValid("if (foo) {\n\ttype T = | A | B;\n} else {\n\ttype T = A | B;\n}"),
			// Parser dialect: TS/TSX preserves raw identifier escapes and raw JSXText entities.
			tsValid("if (foo) {\n\tbar();\n} else {\n\t\\u0062ar();\n}"),
			tsxValid("function f() {\n\tif (foo) {\n\t\treturn <div>&amp;</div>;\n\t} else {\n\t\treturn <div>&</div>;\n\t}\n}"),
			jsxValid("function f() {\n\tif (foo) {\n\t\treturn <div a=\"&amp;\" />;\n\t} else {\n\t\treturn <div a=\"&\" />;\n\t}\n}"),
			// Different statement counts (including after ignoring empty statements).
			jsValid("if (foo) {\n\ta();\n\tb();\n} else {\n\ta();\n}"),
			// Non-if constructs are not checked.
			jsValid("switch (foo) {\n\tcase 1:\n\t\tbar();\n\t\tbreak;\n\tcase 2:\n\t\tbar();\n\t\tbreak;\n}"),
			jsValid("const x = foo ? bar() : bar();"),
		},
		[]rule_tester.InvalidTestCase{
			// Trailing semicolons ignored on various statement kinds (including nested single-statement bodies).
			jsInvalid(
				"function f() {\n\tif (foo) {\n\t\treturn;\n\t} else {\n\t\treturn\n\t}\n}",
				makeError("2", 4, 9, 6, 3),
			),
			jsInvalid(
				"function f() {\n\tif (foo) {\n\t\treturn ;\n\t} else {\n\t\treturn;\n\t}\n}",
				makeError("2", 4, 9, 6, 3),
			),
			jsInvalid(
				"if (foo) {\n\tif (x) bar();\n} else {\n\tif (x) bar()\n}",
				makeError("1", 3, 8, 5, 2),
			),
			jsInvalid(
				"if (foo) {\n\twhile (x) ;\n} else {\n\twhile (x) ;\n}",
				makeError("1", 3, 8, 5, 2),
			),
			jsInvalid(
				"if (foo) {\n\t; bar(); ;\n} else {\n\tbar()\n}",
				makeError("1", 3, 8, 5, 2),
			),
			// Formatting preserving AST inside callbacks (from upstream is-same-statement unit tests).
			jsInvalid(
				"if (a) callback = () => { return (\n42); }; else callback = () => { return (42); };",
				makeError("1", 2, 14, 2, 48),
			),
			jsInvalid(
				"if (a) callback = function* () { yield (\n42); }; else callback = function* () { yield (42); };",
				makeError("1", 2, 14, 2, 54),
			),
			jsInvalid(
				"if (a) callback = () => { left++\n; }; else callback = () => { left++; };",
				makeError("1", 2, 11, 2, 40),
			),
			jsInvalid(
				"if (a) callback = () => { return /* safe */ 42; }; else callback = () => { return 42; };",
				makeError("1", 1, 57, 1, 89),
			),
			// Line break after `get` does not trigger ASI, so both branches define the same getter.
			jsInvalid(
				"if (a) {\n\tclass C { get\n\tx() {} }\n} else {\n\tclass C { get x() {} }\n}",
				makeError("1", 4, 8, 6, 2),
			),
			// Empty composite nodes with differing interior whitespace/comments.
			jsInvalid(
				"if (foo) {\n\tconst f = () => {};\n} else {\n\tconst f = () => { /* empty */ };\n}",
				makeError("1", 3, 8, 5, 2),
			),
			jsInvalid(
				"if (foo) {\n\t{}\n} else {\n\t{ }\n}",
				makeError("1", 3, 8, 5, 2),
			),
			jsInvalid(
				"if (foo) {\n\tconst C = class {};\n} else {\n\tconst C = class { };\n}",
				makeError("1", 3, 8, 5, 2),
			),
			jsInvalid(
				"if (foo) {\n\tconst {} = x;\n} else {\n\tconst { } = x;\n}",
				makeError("1", 3, 8, 5, 2),
			),
			jsInvalid(
				"if (foo) {\n\tswitch (x) {}\n} else {\n\tswitch (x) { }\n}",
				makeError("1", 3, 8, 5, 2),
			),
			// Nested if inside `else` block is checked independently as its own chain.
			jsInvalid(
				"if (a) {\n\tfoo();\n} else {\n\tif (b) {\n\t\tbar();\n\t} else {\n\t\tbar();\n\t}\n}",
				makeError("4", 6, 9, 8, 3),
			),
			// Nested if inside `then` (without braces) is checked independently.
			jsInvalid(
				"if (a)\n\tif (b)\n\t\tbar();\n\telse\n\t\tbar();",
				makeError("3", 5, 3, 5, 9),
			),
			// Outer and inner duplicates both reported.
			jsInvalid(
				"if (a) {\n\tif (b) {\n\t\tx();\n\t} else {\n\t\tx();\n\t}\n} else {\n\tif (b) {\n\t\tx();\n\t} else {\n\t\tx();\n\t}\n}",
				makeError("1", 7, 8, 13, 2),
				makeError("2", 4, 9, 6, 3),
				makeError("8", 10, 9, 12, 3),
			),
			// Empty first branch followed by two identical branches reports only the third pointing to the second.
			jsInvalid(
				"if (a) {\n} else if (b) {\n\tbar();\n} else {\n\tbar();\n}",
				makeError("2", 4, 8, 6, 2),
			),
			// Leading comment before single-statement branch body does not skew reported previous line.
			jsInvalid(
				"if (foo)\n\t// comment\n\tbar();\nelse\n\tbar();",
				makeError("3", 5, 2, 5, 8),
			),
			// CRLF line endings compute 1-based line numbers accurately.
			jsInvalid(
				"if (foo) {\r\n\tbar();\r\n} else {\r\n\tbar();\r\n}",
				makeError("1", 3, 8, 5, 2),
			),
			// JSDoc annotations and JSDoc type/satisfies casts in JS files are treated as comments.
			jsInvalid(
				"if (foo) {\n\t/** @type {string} */\n\tconst x = y;\n} else {\n\tconst x = y;\n}",
				makeError("1", 4, 8, 6, 2),
			),
			jsInvalid(
				"if (foo) {\n\tconst x = /** @type {string} */ (y);\n} else {\n\tconst x = (y);\n}",
				makeError("1", 3, 8, 5, 2),
			),
			jsInvalid(
				"if (foo) {\n\tconst x = /** @satisfies {string} */ (y);\n} else {\n\tconst x = (y);\n}",
				makeError("1", 3, 8, 5, 2),
			),
			jsInvalid(
				"if (foo) {\n\t/** @typedef {number} Bar */\n\tbaz();\n} else {\n\tbaz();\n}",
				makeError("1", 4, 8, 6, 2),
			),
			jsInvalid(
				"if (foo) {\n\t/** @param {number} x */\n\tfunction f(x) { return x; }\n} else {\n\tfunction f(x) { return x; }\n}",
				makeError("1", 4, 8, 6, 2),
			),
			// TypeScript nested generics (`>>` and `>=`) and type-only statements with/without trailing `;`.
			tsInvalid(
				"if (foo) {\n\tconst x: Array<Array<number>> = y;\n} else {\n\tconst x: Array<Array<number> > = y;\n}",
				makeError("1", 3, 8, 5, 2),
			),
			tsInvalid(
				"if (foo) {\n\tconst x: Array<number>=y;\n} else {\n\tconst x: Array<number> = y;\n}",
				makeError("1", 3, 8, 5, 2),
			),
			tsInvalid(
				"if (foo) {\n\ttype T = { a: number; };\n} else {\n\ttype T = { a: number; }\n}",
				makeError("1", 3, 8, 5, 2),
			),
			tsInvalid(
				"if (foo) {\n\ttype T = {};\n} else {\n\ttype T = { };\n}",
				makeError("1", 3, 8, 5, 2),
			),
			tsInvalid(
				"if (foo) {\n\tconst x = <Array<string>>y;\n} else {\n\tconst x = <Array<string> > y;\n}",
				makeError("1", 3, 8, 5, 2),
			),
			// JSX fragments and JS/JSX parser dialect (decoded identifier escapes and JSXText entities).
			jsxInvalid(
				"function f() {\n\tif (foo) {\n\t\treturn <>a</>;\n\t} else {\n\t\treturn < >a</ >;\n\t}\n}",
				makeError("2", 4, 9, 6, 3),
			),
			jsInvalid(
				"if (foo) {\n\tbar();\n} else {\n\t\\u0062ar();\n}",
				makeError("1", 3, 8, 5, 2),
			),
			jsxInvalid(
				"function f() {\n\tif (foo) {\n\t\treturn <div>&amp;</div>;\n\t} else {\n\t\treturn <div>&</div>;\n\t}\n}",
				makeError("2", 4, 9, 6, 3),
			),
			tsxInvalid(
				"function f() {\n\tif (foo) {\n\t\treturn <Box<Array<number>> />;\n\t} else {\n\t\treturn <Box<Array<number> > />;\n\t}\n}",
				makeError("2", 4, 9, 6, 3),
			),
			// TSX closing tags and fragments with comments immediately after `</` (documented difference from upstream)
			// as well as with intervening whitespace.
			tsxInvalid(
				"if (ok) {\n\trender(<div></div>);\n} else {\n\trender(<div><//* note */div>);\n}",
				makeError("1", 3, 8, 5, 2),
			),
			tsxInvalid(
				"if (ok) {\n\trender(<div></div>);\n} else {\n\trender(<div></ /* note */div>);\n}",
				makeError("1", 3, 8, 5, 2),
			),
			tsxInvalid(
				"if (ok) {\n\trender(<div></div>);\n} else {\n\trender(<div></// note\ndiv>);\n}",
				makeError("1", 3, 8, 6, 2),
			),
			tsxInvalid(
				"if (ok) {\n\trender(<></>);\n} else {\n\trender(<><//* note */>);\n}",
				makeError("1", 3, 8, 5, 2),
			),
			tsxInvalid(
				"if (ok) {\n\trender(<></>);\n} else {\n\trender(<></ /* note */>);\n}",
				makeError("1", 3, 8, 5, 2),
			),
			tsxInvalid(
				"if (ok) {\n\trender(<></>);\n} else {\n\trender(<></// note\n>);\n}",
				makeError("1", 3, 8, 6, 2),
			),
		},
	)
}
