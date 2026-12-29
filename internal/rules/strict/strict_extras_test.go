// cspell:ignore trict
// TestStrictComputedAssignmentKey locks in rule behavior inside an evaluated
// computed property name of a destructuring assignment target. The shared
// traversal contract is covered by internal/linter; this test protects the
// rule's listener-to-diagnostic integration.
package strict

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestStrictComputedAssignmentKey(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&StrictRule,
		[]rule_tester.ValidTestCase{
			{
				Code:            `const x = 1;`,
				Options:         "never",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			{
				Code:            `export const x = 1;`,
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:            `({ [(() => { 'use strict'; run(); })()]: target } = source);`,
				Options:         "never",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "never", Line: 1, Column: 14, EndLine: 1, EndColumn: 27},
				},
			},
			// Backslash escapes inside string directives must not be bypassed by pre-filter.
			{
				Code:            `"use \x73trict"; export const x = 1;`,
				LanguageOptions: rule.LanguageOptions{SourceType: "module"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "module", Line: 1, Column: 1, EndLine: 1, EndColumn: 17},
				},
				Output: []string{` export const x = 1;`},
			},
			{
				Code:            `const x = 1; function f() { return x; }`,
				Options:         "global",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "global", Line: 1, Column: 1, EndLine: 1, EndColumn: 40},
				},
			},
		},
	)
}

func TestStrictEnterOnlyListeners(t *testing.T) {
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/strict.js",
		PathKey:  "/strict.js",
	}, "function f() { 'use strict'; return function g() { 'use strict'; }; }\n", core.ScriptKindJS)

	for _, tc := range []struct {
		name       string
		sourceType string
		opts       []any
	}{
		{name: "function", sourceType: "script", opts: []any{"function"}},
		{name: "safe_script", sourceType: "script", opts: []any{"safe"}},
		{name: "global", sourceType: "script", opts: []any{"global"}},
		{name: "never", sourceType: "script", opts: []any{"never"}},
		{name: "module", sourceType: "module", opts: nil},
	} {
		ctx := (rule.RuleContext{
			SourceFile:      sf,
			LanguageOptions: rule.LanguageOptions{SourceType: tc.sourceType},
		}).WithReporter(StrictRule.Name, rule.SeverityError, func(rule.RuleDiagnostic) {})
		listeners := StrictRule.Run(ctx, tc.opts)
		for kind := range listeners {
			phase := uint(kind) / uint(rule.ListenerPhaseStride)
			if phase&1 != 0 && kind != rule.ListenerOnExit(ast.KindEndOfFile) {
				t.Fatalf("%s registered unexpected non-EOF exit listener kind %d", tc.name, kind)
			}
		}
	}
}
