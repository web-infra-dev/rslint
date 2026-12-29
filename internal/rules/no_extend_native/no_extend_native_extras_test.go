// cspell:ignore ntotype rototype
package no_extend_native

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoExtendNativeExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoExtendNativeRule,
		[]rule_tester.ValidTestCase{
			{Code: `var x = Object.keys({});`},
			{
				Code:    `Object["\x70rototype"].a = 1;`,
				Options: []any{map[string]any{"exceptions": []any{"Object"}}},
			},
		},
		[]rule_tester.InvalidTestCase{
			// Escaped computed "prototype" keys must not be bypassed by the pre-filter.
			{
				Code: `Object["\x70rototype"].a = 1;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 1},
				},
			},
			{
				Code: "Object[\"pro\\\ntotype\"].a = 1;",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 1},
				},
			},
			{
				Code: `Object.\u0070rototype.a = 1;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 1},
				},
			},
		},
	)
}

func TestNoExtendNativeOptionCache(t *testing.T) {
	sf := parser.ParseSourceFile(
		ast.SourceFileParseOptions{FileName: "/cache.ts", PathKey: "/cache.ts"},
		"Object.prototype.a = 1;",
		core.ScriptKindTS,
	)
	opts := []any{map[string]any{"exceptions": []any{"Object"}}}
	ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(&rule.FileCache{Options: &rule.OptionCache{}})
	first := parseOptions(ctx, opts)
	second := parseOptions(ctx, opts)
	if !first.exceptions["Object"] || !second.exceptions["Object"] {
		t.Fatal("expected cached exceptions map to contain Object")
	}
}
