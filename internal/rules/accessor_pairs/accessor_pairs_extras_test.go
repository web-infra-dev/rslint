package accessor_pairs

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestAccessorPairsExtras(t *testing.T) {
	getOnly := []any{map[string]any{"getWithoutSet": true, "setWithoutGet": false}}
	both := []any{map[string]any{"getWithoutSet": true, "setWithoutGet": true}}

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&AccessorPairsRule,
		[]rule_tester.ValidTestCase{
			// Complete parenthesized direct and nested descriptors.
			{Code: `Object.defineProperty(o, 'x', ({ get() { return 1; }, set(v) {} }));`, Options: both},
			{Code: `Object.create(null, ({ x: ({ get() { return 1; }, set(v) {} }) }));`, Options: both},
			// getWithoutSet-only option ignores setter-only objects.
			{Code: `const o = { set a(v) {} };`, Options: getOnly},
		},
		[]rule_tester.InvalidTestCase{
			// Parenthesized direct descriptor.
			{
				Code: `Object.defineProperty(o, 'x', ({ set(v) {} }));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "missingGetterInPropertyDescriptor"},
				},
			},
			// Parenthesized nested descriptor in Object.create.
			{
				Code: `Object.create(null, ({ x: ({ set(v) {} }) }));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "missingGetterInPropertyDescriptor"},
				},
			},
			// Parenthesized nested descriptor in Object.defineProperties under getWithoutSet.
			{
				Code:    `Object.defineProperties(o, ({ x: ({ get() { return 1; } }) }));`,
				Options: getOnly,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "missingSetterInPropertyDescriptor"},
				},
			},
			// JS JSDoc @type cast around direct descriptor.
			{
				Code:     `Object.defineProperty(o, 'x', /** @type {any} */ ({ set(v) {} }));`,
				FileName: "jsdoc-direct-descriptor.js",
				TSConfig: "tsconfig.allow-js.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "missingGetterInPropertyDescriptor"},
				},
			},
			// JS JSDoc @type / @satisfies casts around descriptor map and nested descriptor.
			{
				Code:     `Object.create(null, /** @type {any} */ ({ x: /** @satisfies {PropertyDescriptor} */ ({ set(v) {} }) }));`,
				FileName: "jsdoc-nested-descriptor.js",
				TSConfig: "tsconfig.allow-js.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "missingGetterInPropertyDescriptor"},
				},
			},
		},
	)
}

func TestAccessorPairsListenerGates(t *testing.T) {
	t.Parallel()

	runListeners := func(code string, opts []any) rule.RuleListeners {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/gate.ts",
			PathKey:  "/gate.ts",
		}, code, core.ScriptKindTS)
		return AccessorPairsRule.Run(rule.RuleContext{SourceFile: sf}, opts)
	}

	if got := runListeners(`const o = { a: 1 };`, nil); len(got) != 0 {
		t.Fatalf("default options without 'set': expected 0 listeners, got %d", len(got))
	}
	if got := runListeners(`const o = { get a() { return 1; } };`, nil); len(got) != 0 {
		t.Fatalf("default options with only 'get': expected 0 listeners, got %d", len(got))
	}
	getOnly := []any{map[string]any{"getWithoutSet": true, "setWithoutGet": false}}
	if got := runListeners(`const o = { set a(v) {} };`, getOnly); len(got) != 0 {
		t.Fatalf("getWithoutSet-only without 'get': expected 0 listeners, got %d", len(got))
	}
	if got := runListeners(`const o = { get a() { return 1; } };`, getOnly); len(got) == 0 {
		t.Fatal("getWithoutSet-only with 'get': expected listeners to be registered")
	}
}
