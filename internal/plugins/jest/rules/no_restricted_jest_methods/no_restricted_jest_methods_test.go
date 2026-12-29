package no_restricted_jest_methods_test

import (
	"fmt"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/rules/no_restricted_jest_methods"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoRestrictedJestMethodsRule(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&no_restricted_jest_methods.NoRestrictedJestMethodsRule,
		[]rule_tester.ValidTestCase{
			{Code: `jest`},
			{Code: `jest()`},
			{Code: `jest.mock()`},
			{Code: `expect(a).rejects;`},
			{Code: `expect(a);`},
			{
				Code: `import { jest } from '@jest/globals';

jest;
`,
			},
			{
				Code: `const jest = { fn: () => {} };
jest.fn();`,
				Options: []interface{}{
					map[string]interface{}{"fn": nil},
				},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `jest.fn()`,
				Options: []interface{}{
					map[string]interface{}{"fn": nil},
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "restrictedJestMethod",
						Message:   "Use of `fn` is disallowed",
						Line:      1,
						Column:    6,
					},
				},
			},
			{
				Code: `jest["fn"]()`,
				Options: []interface{}{
					map[string]interface{}{"fn": nil},
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "restrictedJestMethod",
						Message:   "Use of `fn` is disallowed",
						Line:      1,
						Column:    6,
					},
				},
			},
			{
				Code: `jest.fn()`,
				Options: []interface{}{
					map[string]interface{}{"fn": ""},
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "restrictedJestMethod",
						Message:   "Use of `fn` is disallowed",
						Line:      1,
						Column:    6,
					},
				},
			},
			{
				Code: `jest.fn().mockImplementation(() => {})`,
				Options: []interface{}{
					map[string]interface{}{"fn": nil},
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "restrictedJestMethod",
						Message:   "Use of `fn` is disallowed",
						Line:      1,
						Column:    6,
					},
				},
			},
			{
				Code: `(jest.fn)()`,
				Options: []interface{}{
					map[string]interface{}{"fn": nil},
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "restrictedJestMethod",
						Message:   "Use of `fn` is disallowed",
						Line:      1,
						Column:    7,
					},
				},
			},
			{
				Code: `jest.mock()`,
				Options: []interface{}{
					map[string]interface{}{"mock": "Do not use mocks"},
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "restrictedJestMethodWithMessage",
						Message:   "Do not use mocks",
						Line:      1,
						Column:    6,
					},
				},
			},
			{
				Code: `jest["mock"]()`,
				Options: []interface{}{
					map[string]interface{}{"mock": "Do not use mocks"},
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "restrictedJestMethodWithMessage",
						Message:   "Do not use mocks",
						Line:      1,
						Column:    6,
					},
				},
			},
			{
				Code: `import { jest } from '@jest/globals';

jest.advanceTimersByTime();
`,
				Options: []interface{}{
					map[string]interface{}{"advanceTimersByTime": nil},
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "restrictedJestMethod",
						Message:   "Use of `advanceTimersByTime` is disallowed",
						Line:      3,
						Column:    6,
					},
				},
			},
			{
				Code: `const { jest } = require('@jest/globals');

jest.advanceTimersByTime();
`,
				Options: []interface{}{
					map[string]interface{}{"advanceTimersByTime": nil},
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "restrictedJestMethod",
						Message:   "Use of `advanceTimersByTime` is disallowed",
						Line:      3,
						Column:    6,
					},
				},
			},
			// The reported range starts at the first member entry — the method
			// name, since the `jest` head is not a member entry — whose Pos()
			// includes leading trivia. Without trimming these report from the
			// whitespace right after the dot.
			{
				Code: `jest. /* c */ advanceTimersByTime();`,
				Options: []interface{}{
					map[string]interface{}{"advanceTimersByTime": nil},
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedJestMethod", Line: 1, Column: 15, EndColumn: 34},
				},
			},
			{
				Code: "jest.\n  advanceTimersByTime();",
				Options: []interface{}{
					map[string]interface{}{"advanceTimersByTime": nil},
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedJestMethod", Line: 2, Column: 3, EndLine: 2, EndColumn: 22},
				},
			},
		},
	)
}

func TestNoRestrictedJestMethodsLargeOptionList(t *testing.T) {
	largeMap := make(map[string]interface{}, 12)
	for i := range 10 {
		largeMap[fmt.Sprintf("method%d", i)] = nil
	}
	largeMap["fn"] = nil
	largeMap["mock"] = "Do not use mocks"
	largeOpts := []interface{}{largeMap}

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&no_restricted_jest_methods.NoRestrictedJestMethodsRule,
		[]rule_tester.ValidTestCase{
			{Code: `jest.spyOn(obj, 'm');`, Options: largeOpts},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:    `jest.fn();`,
				Options: largeOpts,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedJestMethod", Message: "Use of `fn` is disallowed", Line: 1, Column: 6},
				},
			},
			{
				Code:    `jest.mock();`,
				Options: largeOpts,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "restrictedJestMethodWithMessage", Message: "Do not use mocks", Line: 1, Column: 6},
				},
			},
		},
	)

	// Small option lists pre-filter on method names; large lists (> 8) skip
	// per-method text scans and keep the listener registered when Jest is present.
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/a.ts", PathKey: "/a.ts"}, `jest.spyOn(obj, 'm');`, core.ScriptKindTS)
	ctx := rule.RuleContext{SourceFile: sf}
	smallOpts := []any{map[string]interface{}{"fn": nil, "mock": nil}}
	if listeners := no_restricted_jest_methods.NoRestrictedJestMethodsRule.Run(ctx, smallOpts); listeners != nil {
		t.Fatalf("expected small option list without matching method to skip file, got %d listeners", len(listeners))
	}
	if listeners := no_restricted_jest_methods.NoRestrictedJestMethodsRule.Run(ctx, largeOpts); len(listeners) == 0 {
		t.Fatal("expected large option list (> 8) to bypass per-method pre-filter and keep listener registered")
	}
}
