package no_children_prop

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoChildrenPropGatingEdgeCases(t *testing.T) {
	// With allowFunctions: true, nested/arg functions must still report even when
	// the identifier `children` does not appear anywhere in the file.
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoChildrenPropRule, []rule_tester.ValidTestCase{
		{Code: `export const App = () => <div className="x" />;`, Tsx: true},
	}, []rule_tester.InvalidTestCase{
		{
			Code:    `<div>{() => {}}</div>;`,
			Tsx:     true,
			Options: map[string]interface{}{"allowFunctions": true},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "nestFunction"}},
		},
		{
			Code:    `React.createElement('div', {}, () => {});`,
			Tsx:     true,
			Options: map[string]interface{}{"allowFunctions": true},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "passFunctionAsArgs"}},
		},
		{
			Code:   `React.createElement('div', { child\u0072en: 'x' });`,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "passChildrenAsArgs"}},
		},
	})

	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/plain.tsx", PathKey: "/plain.tsx"}, `export const App = () => <div />;`, core.ScriptKindTSX)
	if listeners := NoChildrenPropRule.Run(rule.RuleContext{SourceFile: sf}, nil); len(listeners) != 0 {
		t.Fatalf("expected 0 listeners with default options when `children` is absent, got %d", len(listeners))
	}
	if listeners := NoChildrenPropRule.Run(rule.RuleContext{SourceFile: sf}, []any{map[string]any{"allowFunctions": true}}); listeners[ast.KindJsxElement] == nil {
		t.Fatal("expected JsxElement listener when allowFunctions is true even without `children`")
	}
}
