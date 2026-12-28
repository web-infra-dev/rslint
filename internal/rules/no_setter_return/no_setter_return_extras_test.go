package no_setter_return

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoSetterReturnExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoSetterReturnRule,
		[]rule_tester.ValidTestCase{
			// Files containing "set" without descriptor calls still allow expression arrows.
			{Code: `const m = new Map(); m.set('k', 1); const fn = (v: number) => v + 1;`},
			// Parenthesized descriptor with bare return is still valid.
			{Code: `Object.defineProperty(o, 'x', ({ set(v) { return; } }));`},
			// Parenthesized descriptor with shadowed Object is ignored.
			{Code: `function f(Object: any) { Object.defineProperty(o, 'x', ({ set(v) { return 1; } })); }`},
		},
		[]rule_tester.InvalidTestCase{
			// Parenthesized direct descriptor in Object.defineProperty.
			{
				Code: `Object.defineProperty(o, 'x', ({ set(v) { return 1; } }));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "returnsValue", Line: 1, Column: 43},
				},
			},
			// Parenthesized direct descriptor and setter function in Reflect.defineProperty.
			{
				Code: `Reflect.defineProperty(o, 'x', ({ set: (function(v: any) { return 1; }) }));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "returnsValue", Line: 1, Column: 60},
				},
			},
			// Parenthesized nested descriptor in Object.defineProperties.
			{
				Code: `Object.defineProperties(o, ({ x: ({ set(v) { return 1; } }) }));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "returnsValue", Line: 1, Column: 46},
				},
			},
			// Parenthesized nested descriptor with parenthesized arrow expression setter in Object.create.
			{
				Code: `Object.create(null, ({ x: ({ set: ((v: any) => v) }) }));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "returnsValue", Line: 1, Column: 48},
				},
			},
			// Parenthesized receiver, bracket key, descriptor, and setter function.
			{
				Code: `(Object)[('defineProperty')](o, 'x', ({ set: (function(v: any) { return 1; }) }));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "returnsValue", Line: 1, Column: 66},
				},
			},
			// Escaped descriptor method and property name still pass pre-filter gates.
			{
				// cspell:disable-next-line
				Code: `Object['define\x50roperty'](o, 'x', { '\u0073et'(v: any) { return 1; } });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "returnsValue", Line: 1, Column: 60},
				},
			},
			// JS JSDoc @type cast around descriptor and setter function.
			{
				Code:     `Object.defineProperty(o, 'x', /** @type {any} */ ({ set: /** @type {any} */ (function (v) { return 1; }) }));`,
				FileName: "jsdoc-setter-descriptor.js",
				TSConfig: "tsconfig.allow-js.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "returnsValue"},
				},
			},
		},
	)
}

func TestNoSetterReturnListenerGates(t *testing.T) {
	t.Parallel()

	runListeners := func(code string) rule.RuleListeners {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/gate.ts",
			PathKey:  "/gate.ts",
		}, code, core.ScriptKindTS)
		return NoSetterReturnRule.Run(rule.RuleContext{SourceFile: sf}, nil)
	}

	if got := runListeners(`function f(x: number) { return x + 1; }`); len(got) != 0 {
		t.Fatalf("without 'set': expected 0 listeners, got %d", len(got))
	}
	if got := runListeners(`const fn = (x: number) => x; map.set('a', fn);`); got[ast.KindArrowFunction] != nil {
		t.Fatal("without descriptor call: expected ArrowFunction listener to be omitted")
	}
	if got := runListeners(`Object.defineProperty(o, 'x', { set: v => v });`); got[ast.KindArrowFunction] == nil {
		t.Fatal("with descriptor call: expected ArrowFunction listener to be registered")
	}
}
