package no_setter_return

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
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
			// Line suppression on the inner expression suppresses the parenthesized arrow body.
			{
				Code: `Object.defineProperty(obj, "x", {
  set: (value => (
    store.x = value // eslint-disable-line test
  ))
});`,
			},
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
			// Parenthesized arrow expression body reports the unwrapped ESTree body expression.
			{
				Code: `Object.defineProperty(obj, "x", {
  set: (value => (
    store.x = value
  ))
});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "returnsValue", Line: 3, Column: 5, EndLine: 3, EndColumn: 20},
				},
			},
			{
				Code: `Object.defineProperty(obj, "x", {
  set: (value => (
    store.x = value
  ))
});`,
				FileName: "wrapped-arrow-body.js",
				TSConfig: "tsconfig.allow-js.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "returnsValue", Line: 3, Column: 5, EndLine: 3, EndColumn: 20},
				},
			},
			// Parenthesized object-literal arrow body reports `{ x: value }`, not the outer parens.
			{
				Code: `Object.defineProperty(obj, "x", {
  set: (value => (
    { x: value }
  ))
});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "returnsValue", Line: 3, Column: 5, EndLine: 3, EndColumn: 17},
				},
			},
			// JS JSDoc @type cast around arrow expression body unwraps to the inner expression.
			{
				Code: `Object.defineProperty(obj, "x", {
  set: (value => /** @type {any} */ (
    store.x = value
  ))
});`,
				FileName: "jsdoc-arrow-body.js",
				TSConfig: "tsconfig.allow-js.json",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "returnsValue", Line: 3, Column: 5, EndLine: 3, EndColumn: 20},
				},
			},
			// Authored TypeScript assertion inside parens strips parens while keeping `as`.
			{
				Code: `Object.defineProperty(obj, "x", {
  set: ((value: any) => (
    value as any
  ))
});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "returnsValue", Line: 3, Column: 5, EndLine: 3, EndColumn: 17},
				},
			},
		},
	)
}

func TestNoSetterReturnDisableLineOnWrappedArrowBody(t *testing.T) {
	t.Parallel()

	const code = `Object.defineProperty(obj, "x", {
  set: (value => (
    store.x = value // eslint-disable-line no-setter-return
  ))
});`

	for _, tc := range []struct {
		name     string
		fileName string
		tsConfig string
	}{
		{name: "ts", fileName: "wrapped-arrow-disable.ts", tsConfig: "tsconfig.json"},
		{name: "js", fileName: "wrapped-arrow-disable.js", tsConfig: "tsconfig.allow-js.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
			program, sourceFile, err := helper.CreateTestProgram(code, tc.fileName, tc.tsConfig)
			if err != nil {
				t.Fatal(err)
			}

			var diagnostics []rule.RuleDiagnostic
			engine.LintSingleFile(engine.LintSingleFileOptions{
				Program:     lintprogram.NewFromCompiler(program),
				File:        sourceFile.FileName().AsString(),
				HasTypeInfo: true,
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{
						{
							Name:     NoSetterReturnRule.Name,
							Severity: rule.SeverityError,
							Run: func(ctx rule.RuleContext) rule.RuleListeners {
								return NoSetterReturnRule.Run(ctx, nil)
							},
						},
					}
				},
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandNone,
					Report: func(d rule.RuleDiagnostic) {
						diagnostics = append(diagnostics, d)
					},
				},
			})

			if len(diagnostics) != 0 {
				t.Fatalf("diagnostics = %d, want 0 (first: %+v)", len(diagnostics), diagnostics[0])
			}
		})
	}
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
