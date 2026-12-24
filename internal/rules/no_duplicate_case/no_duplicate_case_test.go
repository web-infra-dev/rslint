package no_duplicate_case

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoDuplicateCaseRule(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoDuplicateCaseRule,
		[]rule_tester.ValidTestCase{
			{Code: `switch (a) { case 1: break; case 2: break; }`},
			{Code: `switch (a) { case 1: break; case "1": break; }`},
			{Code: `switch (a) { case 1: break; default: break; }`},
			{Code: `switch (a) { case "a": break; case "b": break; }`},
			{Code: `switch (a) { case a: break; case b: break; }`},
			// String literals with comment-like content should not be corrupted
			{Code: `switch (a) { case "http://example.com": break; case "other": break; }`},
			{Code: `switch (a) { case "a /* b */": break; case "a": break; }`},
			// String literals with different whitespace should not be collapsed
			{Code: `switch (a) { case "hello  world": break; case "hello world": break; }`},
			// Regex literals should not be confused with comments
			{Code: `switch (a) { case /foo/: break; case /bar/: break; }`},
			{Code: `switch (a) { case /foo/i: break; case /bar/g: break; }`},
			// Token fast path must preserve exact source token text (quotes, numeric format, escapes, keywords)
			{Code: `switch (a) { case "1": break; case '1': break; }`},
			{Code: `switch (a) { case 1: break; case 0x1: break; }`},
			{Code: `switch (a) { case a: break; case \u0061: break; }`},
			{Code: `switch (a) { case true: break; case false: break; case null: break; case this: break; }`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `switch (a) { case 1: break; case 1: break; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 29},
				},
			},
			{
				Code: `switch (a) { case "a": break; case "a": break; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 31},
				},
			},
			{
				Code: `switch (a) { case 1: break; case 2: break; case 1: break; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 44},
				},
			},
			{
				Code: `switch (a) { case a: break; case a: break; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 29},
				},
			},
			// Regex containing /* in character class should not be confused with comment
			{
				Code: `switch (a) { case /[/*]/: break; case /[/*]/: break; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 34},
				},
			},
			// Comments outside strings should still be stripped for comparison
			{
				Code: `switch (a) { case /*a*/ 1: break; case 1: break; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 35},
				},
			},
			// Token fast path on keywords and trimmed comments must not panic or miss duplicates
			{
				Code: `switch (a) { case /* c */ true: break; case true: break; case null: break; case null: break; case this: break; case this: break; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 40},
					{MessageId: "unexpected", Line: 1, Column: 76},
					{MessageId: "unexpected", Line: 1, Column: 112},
				},
			},
		},
	)
}
