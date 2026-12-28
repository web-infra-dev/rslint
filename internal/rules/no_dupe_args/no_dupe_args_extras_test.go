package no_dupe_args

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

func TestNoDupeArgsExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoDupeArgsRule,
		[]rule_tester.ValidTestCase{
			{Code: `function f() {}`},
			{Code: `function f(a) {}`},
			{Code: `function f(a, b) {}`},
			{Code: `function f(a, b, c, d) {}`},
			{Code: `function f(a, b, c, d, e, g) {}`},
			{Code: `function f({ a, b }) {}`},
		},
		[]rule_tester.InvalidTestCase{
			// Single destructuring parameter with duplicate binding name.
			{
				Code: `function f({ a, b: a }) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 20},
				},
			},
			// Two plain-identifier duplicate parameters.
			{
				Code: `function f(a, a) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 15},
				},
			},
			// Duplicate detected after promoting from stack buffer to map (>4 params).
			{
				Code: `function f(a, b, c, d, e, a) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 27},
				},
			},
			// Duplicate within first 4 params followed by additional params beyond buffer.
			{
				Code: `function f(a, b, a, c, d, e, b) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 18},
					{MessageId: "unexpected", Line: 1, Column: 30},
				},
			},
		},
	)
}

func TestNoDupeArgsMalformedEmptyIdentifiersIgnored(t *testing.T) {
	for _, code := range []string{
		`function f(= 1, = 2) {}`,
		`function f(..., ...) {}`,
		`function f(?, ?) {}`,
	} {
		sf := parser.ParseSourceFile(
			ast.SourceFileParseOptions{FileName: "/malformed.ts", PathKey: "/malformed.ts"},
			code,
			core.ScriptKindTS,
		)
		binder.BindSourceFile(sf)
		var diagnostics []rule.RuleDiagnostic
		ctx := (rule.RuleContext{SourceFile: sf}).WithReporter(NoDupeArgsRule.Name, rule.SeverityError, func(d rule.RuleDiagnostic) {
			diagnostics = append(diagnostics, d)
		})
		listeners := NoDupeArgsRule.Run(ctx, nil)
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			if fn := listeners[n.Kind]; fn != nil {
				fn(n)
			}
			n.ForEachChild(func(child *ast.Node) bool {
				walk(child)
				return false
			})
		}
		walk(sf.AsNode())
		if len(diagnostics) != 0 {
			t.Fatalf("code %q: got %d diagnostics (%+v), want 0", code, len(diagnostics), diagnostics)
		}
	}
}
