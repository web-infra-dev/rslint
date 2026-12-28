package getter_return

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestGetterReturnExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&GetterReturnRule,
		[]rule_tester.ValidTestCase{
			{Code: `const o = { a: 1, b: 2 };`},
			{Code: `const v = map.get('k'); const o = { a: v };`},
		},
		[]rule_tester.InvalidTestCase{
			// Escaped descriptor method and key still pass pre-filter gates.
			{
				// cspell:disable-next-line
				Code: `Object['define\x50roperty'](o, 'x', { '\u0067et'() {} });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expected"},
				},
			},
			// Parenthesized nested descriptor in Object.create.
			{
				Code: `Object.create(null, ({ x: ({ get() {} }) }));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expected"},
				},
			},
			// JS JSDoc @type cast around descriptor and getter function.
			{
				Code:     `Object.defineProperty(o, 'x', /** @type {any} */ ({ get: /** @type {any} */ (function () {}) }));`,
				FileName: "jsdoc-getter-descriptor.js",
				TSConfig: "tsconfig.allow-js.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expected"},
				},
			},
		},
	)
}

func TestGetterReturnListenerGates(t *testing.T) {
	t.Parallel()

	runListeners := func(code string) rule.RuleListeners {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/gate.ts",
			PathKey:  "/gate.ts",
		}, code, core.ScriptKindTS)
		return GetterReturnRule.Run(rule.RuleContext{SourceFile: sf}, nil)
	}

	if got := runListeners(`const o = { a: 1 };`); len(got) != 0 {
		t.Fatalf("without 'get': expected 0 listeners, got %d", len(got))
	}
	if got := runListeners(`const o = { get a() { return 1; } };`); got[ast.KindObjectLiteralExpression] != nil {
		t.Fatal("without descriptor call: expected ObjectLiteralExpression listener to be omitted")
	}
	if got := runListeners(`Object.defineProperty(o, 'x', { get() { return 1; } });`); got[ast.KindObjectLiteralExpression] == nil {
		t.Fatal("with descriptor call: expected ObjectLiteralExpression listener to be registered")
	}
}
