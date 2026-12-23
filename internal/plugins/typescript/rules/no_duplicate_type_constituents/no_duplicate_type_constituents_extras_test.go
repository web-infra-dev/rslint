package no_duplicate_type_constituents

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoDuplicateTypeConstituentsExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoDuplicateTypeConstituentsRule, []rule_tester.ValidTestCase{
		// Differing template literal types inside anonymous object types
		{Code: "type T = { a: `foo${string}` } | { a: `bar${string}` };"},
		{Code: "type T = { a: `foo${string}` } | { a: `foo${number}` };"},
		{Code: "type T = { a: `a${string}b${number}c` } | { a: `a${string}x${number}c` };"},
		{Code: "type T = `foo${string}` | `bar${string}`;"},
	}, []rule_tester.InvalidTestCase{
		// Duplicate anonymous types containing template literal types
		{
			Code:   "type T = { a: `foo${string}` } | { a: `foo${string}` };",
			Output: []string{"type T = { a: `foo${string}` }  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with { a: `foo${string}` }.",
				},
			},
		},
		{
			Code:   "type T = { a: `a${string}b${number}c` } | { a: `a${string}b${number}c` };",
			Output: []string{"type T = { a: `a${string}b${number}c` }  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with { a: `a${string}b${number}c` }.",
				},
			},
		},
		// Duplicate following a template-literal-bearing constituent (union & intersection)
		{
			Code:   "type U = { a: `foo${string}` } | { b: number } | { b: number };",
			Output: []string{"type U = { a: `foo${string}` } | { b: number }  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with { b: number }.",
				},
			},
		},
		{
			Code:   "type V = { a: `x${string}` } & { b: number } & { b: number };",
			Output: []string{"type V = { a: `x${string}` } & { b: number }  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Intersection type constituent is duplicated with { b: number }.",
				},
			},
		},
		// Top-level template literal types
		{
			Code:   "type W = `foo${string}` | `foo${string}`;",
			Output: []string{"type W = `foo${string}`  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with `foo${string}`.",
				},
			},
		},
		// Parenthesized and leading-operator variants
		{
			Code:   "type P = ({ a: `x${string}` }) | ({ a: `x${string}` });",
			Output: []string{"type P = ({ a: `x${string}` })  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with { a: `x${string}` }.",
				},
			},
		},
		{
			Code:   "type L = | { a: `x${string}` } | { a: `x${string}` };",
			Output: []string{"type L = | { a: `x${string}` }  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with { a: `x${string}` }.",
				},
			},
		},
		// Duplicate at index 0 of a parenthesized inner union (triggers forward separator scan)
		{
			Code:   "type N = { a: `x${string}` } | ({ a: `x${string}` } | number);",
			Output: []string{"type N = { a: `x${string}` } | (  number);"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with { a: `x${string}` }.",
				},
			},
		},
		{
			Code:   "type Q = (string) | (string);",
			Output: []string{"type Q = (string)  ;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "duplicate",
					Message:   "Union type constituent is duplicated with string.",
				},
			},
		},
	})
}
