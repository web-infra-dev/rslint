package no_shadow

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoShadowExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoShadowRule,
		[]rule_tester.ValidTestCase{
			// builtinGlobals: true honors config `off` and inline `/* global X:off */`.
			{
				Code:    `const Object = 1;`,
				Options: []any{map[string]any{"builtinGlobals": true}},
				Globals: map[string]any{"Object": "off"},
			},
			{
				Code:    `/* global Object:off */ const Object = 1;`,
				Options: []any{map[string]any{"builtinGlobals": true}},
			},
			// builtinGlobals: true respects ecmaVersion gating (globalThis is ES2020+).
			{
				Code:            `const globalThis = 1;`,
				Options:         []any{map[string]any{"builtinGlobals": true}},
				LanguageOptions: rule.LanguageOptions{ECMAVersion: 2015},
			},
			// allow list suppresses shadowing of both outer bindings and builtinGlobals.
			{
				Code:    `const a = 1; function f(a, Object) { return [a, Object]; }`,
				Options: []any{map[string]any{"builtinGlobals": true, "allow": []any{"a", "Object"}}},
			},
		},
		[]rule_tester.InvalidTestCase{
			// builtinGlobals: true reports shadowing ECMAScript, config, and inline globals.
			{
				Code:    `const Promise = 1;`,
				Options: []any{map[string]any{"builtinGlobals": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noShadowGlobal", Line: 1, Column: 7},
				},
			},
			{
				Code:    `const customGlobal = 1;`,
				Options: []any{map[string]any{"builtinGlobals": true}},
				Globals: map[string]any{"customGlobal": "readonly"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noShadowGlobal", Line: 1, Column: 7},
				},
			},
			{
				Code:    `/* global inlineGlobal */ const inlineGlobal = 1;`,
				Options: []any{map[string]any{"builtinGlobals": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noShadowGlobal", Line: 1, Column: 33},
				},
			},
			{
				Code:            `const globalThis = 1;`,
				Options:         []any{map[string]any{"builtinGlobals": true}},
				LanguageOptions: rule.LanguageOptions{ECMAVersion: 2020},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noShadowGlobal", Line: 1, Column: 7},
				},
			},
		},
	)
}

// TestNoShadowOptionCacheCoreAndTSESLintIsolation verifies that core no-shadow
// and @typescript-eslint/no-shadow do not collide in OptionCache even if they
// receive the exact same raw options slice (their default `hoist` modes differ:
// `functions` vs `functions-and-types`).
func TestNoShadowOptionCacheCoreAndTSESLintIsolation(t *testing.T) {
	t.Parallel()

	// Inner `type U` appears before outer `type U` in the same parent scope.
	// Core defaults to hoist:"functions" (TDZ suppresses -> 0 diagnostics);
	// @typescript-eslint/no-shadow defaults to hoist:"functions-and-types" (1 diagnostic).
	tdzSource := `function f() { { type U = string; } type U = number; }`
	tdzFile := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/tdz.ts", PathKey: "/tdz.ts"}, tdzSource, core.ScriptKindTS)
	binder.BindSourceFile(tdzFile)

	// Explicit option slice without `hoist` so each variant must keep its own default hoist.
	sharedRawOptions := []any{map[string]any{"allow": []any{"ignored"}}}
	var optCache rule.OptionCache

	runTDZ := func(runFn func(rule.RuleContext, []any) rule.RuleListeners) int {
		fileCache := rule.NewFileCache()
		fileCache.Options = &optCache
		count := 0
		ctx := (rule.RuleContext{
			SourceFile: tdzFile,
		}).WithFileCache(fileCache).WithReporter("no-shadow", rule.SeverityError, func(rule.RuleDiagnostic) {
			count++
		})
		listeners := runFn(ctx, sharedRawOptions)
		if fn := listeners[rule.ListenerOnExit(ast.KindEndOfFile)]; fn != nil {
			fn(tdzFile.EndOfFileToken)
		}
		return count
	}

	if got := runTDZ(NoShadowRule.Run); got != 0 {
		t.Fatalf("core no-shadow (hoist: functions) reported %d diagnostics on hoisted type, want 0", got)
	}
	if got := runTDZ(RunTSESLint); got != 1 {
		t.Fatalf("RunTSESLint (hoist: functions-and-types) reported %d diagnostics on hoisted type, want 1", got)
	}
	if got := runTDZ(NoShadowRule.Run); got != 0 {
		t.Fatalf("core no-shadow after RunTSESLint reported %d diagnostics, want 0 (cache collision)", got)
	}
}
