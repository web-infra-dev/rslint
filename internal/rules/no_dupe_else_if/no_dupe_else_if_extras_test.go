package no_dupe_else_if

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoDupeElseIfExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoDupeElseIfRule,
		[]rule_tester.ValidTestCase{
			// Different string quote styles produce different literal tokens.
			{Code: `if (a === 'x') {} else if (a === "x") {}`},
			// Different regex flags produce different regex tokens.
			{Code: `if (/a/g.test(x)) {} else if (/a/i.test(x)) {}`},
			// Different numeric literal spellings stay distinct under token comparison.
			{Code: `if (a === 1) {} else if (a === 0x1) {}`},
			{Code: `if (a === 1) {} else if (a === 1.0) {}`},
			{Code: `if (a === 1000) {} else if (a === 1_000) {}`},
			{Code: `if (a === 1n) {} else if (a === 0x1n) {}`},
			// Nested parentheses remain visible tokens inside compound expressions.
			{Code: `if ((a) + b) {} else if (a + b) {}`},
			// Regex and template literals preserve internal whitespace in their leaf tokens.
			{Code: `if (/a b/g.test(x)) {} else if (/a  b/g.test(x)) {}`},
			{Code: "if (`a${x} b`) {} else if (`a${x}  b`) {}"},
			// Explicit semicolon after return produces a different token stream.
			{
				Code: `if (items.some(item => { return item.active; })) {
  first();
} else if (items.some(item => {
  return;
  item.active;
})) {
  second();
}`,
			},
			// TSX preserves raw JSXText entities.
			{
				Code:     `if (<div>&amp;</div>) {} else if (<div>&</div>) {}`,
				FileName: "jsx-text.tsx",
			},
		},
		[]rule_tester.InvalidTestCase{
			// Comments and whitespace trivia are ignored when comparing tokens.
			{
				Code: `if (a /* c1 */ === b) {} else if (a === /* c2 */ b) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 35},
				},
			},
			{
				Code: "if (a\n===\nb) {} else if (a === b) {}",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 3, Column: 16},
				},
			},
			// Identical string, regex, number, and template token streams are duplicates.
			{
				Code: `if (a === 'x') {} else if (a === 'x') {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 28},
				},
			},
			{
				Code: `if (/a/g.test(x)) {} else if (/a/g.test(x)) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 31},
				},
			},
			{
				Code: `if (a === 0x1) {} else if (a === 0x1) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 28},
				},
			},
			{
				Code: "if (`a${x}`) {} else if (`a${x}`) {}",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 26},
				},
			},
			// ASI after `return` splits the callback body into two statements, but
			// the ordered token stream still matches ESLint's equalTokens check.
			{
				Code: `if (items.some(item => { return item.active; })) {
  first();
} else if (items.some(item => {
  return
    item.active;
})) {
  second();
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 3, Column: 12, EndLine: 6, EndColumn: 3},
				},
			},
			{
				Code: `if (items.some(item => { return item.active; })) {
  first();
} else if (items.some(item => {
  return
    item.active;
})) {
  second();
}`,
				FileName: "asi-return.js",
				TSConfig: "tsconfig.allow-js.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 3, Column: 12, EndLine: 6, EndColumn: 3},
				},
			},
			// Other ASI-induced structural splits with identical ordered tokens.
			{
				Code: "if (run(() => { a++\n  b; })) {} else if (run(() => { a\n  ++b; })) {}",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 2, Column: 22},
				},
			},
			{
				Code: "if (run(class { get x() {} })) {} else if (run(class { get\n  x() {} })) {}",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 44},
				},
			},
			// Nested TypeScript generics split `>>` cleanly across child boundaries.
			{
				Code: `if (foo<Array<number>>()) {} else if (foo<Array<number> >()) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 39},
				},
			},
			// JS/JSX parser dialect decodes identifiers and JSXText entities.
			{
				Code:     `if (a) {} else if (\u0061) {}`,
				FileName: "escaped-ident.js",
				TSConfig: "tsconfig.allow-js.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 20},
				},
			},
			{
				Code:     `if (<div>&amp;</div>) {} else if (<div>&</div>) {}`,
				FileName: "jsx-text.jsx",
				TSConfig: "tsconfig.allow-js.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 35},
				},
			},
		},
	)
}
