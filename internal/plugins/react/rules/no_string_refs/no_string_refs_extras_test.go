package no_string_refs

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoStringRefsRuleExtras(t *testing.T) {
	legacy := map[string]interface{}{"react": map[string]interface{}{"version": "18.2.0"}}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoStringRefsRule, []rule_tester.ValidTestCase{
		// Intentional divergence: upstream checks ESTree `property.name` without
		// checking `computed`, so these variable/private-key accesses are false
		// positives there. Neither expression necessarily accesses React's public
		// `refs` property.
		{Code: `class Hello extends React.Component { componentDidMount() { const refs = "not-react-refs"; var c = this[refs]; } }`, Tsx: true, Settings: legacy},
		{Code: `class Hello extends React.Component { #refs; componentDidMount() { var c = this.#refs; } }`, Tsx: true, Settings: legacy},
		// Intentional divergence for the same reason: `createClass` is a variable
		// key, not necessarily the configured property name.
		{Code: `const createClass = "not-the-factory"; var Hello = React[createClass]({ componentDidMount() { var c = this.refs.foo; } });`, Tsx: true, Settings: map[string]interface{}{"react": map[string]interface{}{"version": "18.2.0", "createClass": "createClass"}}},
		// A source annotation overrides settings in both directions.
		{Code: `/** @jsx Preact.h */ class Hello extends Other.Component { componentDidMount() { var c = this.refs.foo; } }`, Tsx: true, Settings: map[string]interface{}{"react": map[string]interface{}{"version": "18.2.0", "pragma": "Other"}}},
	}, []rule_tester.InvalidTestCase{
		// A literal superclass key identifies a React component.
		{
			Code: `
class Hello extends React['Component'] {
  componentDidMount() { var c = this.refs.foo; }
}
`,
			Tsx:      true,
			Settings: legacy,
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "thisRefsDeprecated", Line: 3, Column: 33}},
		},
		{Code: `/** @jsx Preact.h */ class Hello extends Preact.Component { componentDidMount() { var c = this.refs.foo; } }`, Tsx: true, Settings: map[string]interface{}{"react": map[string]interface{}{"version": "18.2.0", "pragma": "Other"}}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "thisRefsDeprecated", Line: 1, Column: 91}}},
		{Code: `/** @jsx Preact.h */ var Hello = Preact.createClass({ componentDidMount() { var c = this.refs.foo; } });`, Tsx: true, Settings: map[string]interface{}{"react": map[string]interface{}{"version": "18.2.0", "pragma": "Other", "createClass": "createClass"}}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "thisRefsDeprecated", Line: 1, Column: 85}}},
		{Code: `class Hello extends React.Component { componentDidMount() { var c = this.refs.foo; } }`, Tsx: true, Settings: map[string]interface{}{"react": map[string]interface{}{"defaultVersion": "18.2.0"}}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "thisRefsDeprecated", Line: 1, Column: 69}}},
		{Code: `class Hello extends React.Component { componentDidMount() { var c = this.refs.foo; } }`, Tsx: true, Settings: map[string]interface{}{"react": map[string]interface{}{"version": "detect", "defaultVersion": "18.2.0"}}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "thisRefsDeprecated", Line: 1, Column: 69}}},
		{Code: `class Hello extends React.Component { componentDidMount() { var c = this.refs.foo; } }`, Tsx: true, Settings: map[string]interface{}{"react": map[string]interface{}{"version": 17}}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "thisRefsDeprecated", Line: 1, Column: 69}}},
		// String refs are deprecated on custom JSX components as well as intrinsic
		// elements; the listener intentionally does not filter by tag kind.
		{Code: `<Widget ref="instance" />`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "stringInRefDeprecated", Line: 1, Column: 9}}},
		{Code: `<UI.Widget ref={'instance'} />`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "stringInRefDeprecated", Line: 1, Column: 12}}},
		// ESTree erases these parentheses while ts-go retains them.
		{Code: `var Hello = createReactClass({ componentDidMount: (function() { var c = this.refs.foo; }) });`, Tsx: true, Settings: legacy, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "thisRefsDeprecated", Line: 1, Column: 73}}},
		{Code: `var Hello = createReactClass({ componentDidMount: (() => this.refs.foo) });`, Tsx: true, Settings: legacy, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "thisRefsDeprecated", Line: 1, Column: 58}}},
		// CallExpression and NewExpression both expose a callee in ESTree; the
		// create-react-class factory also returns its constructor explicitly.
		{Code: `var Hello = new createReactClass({ componentDidMount() { var c = this.refs.foo; } });`, Tsx: true, Settings: legacy, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "thisRefsDeprecated", Line: 1, Column: 66}}},
		{Code: `var Hello = new React.createClass({ componentDidMount() { var c = this.refs.foo; } });`, Tsx: true, Settings: map[string]interface{}{"react": map[string]interface{}{"version": "18.2.0", "createClass": "createClass"}}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "thisRefsDeprecated", Line: 1, Column: 67}}},
	})
}

func TestNoStringRefsListenerGating(t *testing.T) {
	t.Parallel()
	sfWithRefs := parser.ParseSourceFile(
		ast.SourceFileParseOptions{FileName: "/refs.tsx", PathKey: "/refs.tsx"},
		`class C extends React.Component { m() { return this.refs.foo; } }`,
		core.ScriptKindTSX,
	)
	// React >= 18.3 (and default "latest"): must NOT register PropertyAccessExpression.
	if listeners := NoStringRefsRule.Run(rule.RuleContext{SourceFile: sfWithRefs}, nil); listeners[ast.KindPropertyAccessExpression] != nil {
		t.Fatal("expected PropertyAccessExpression listener to be skipped when checkRefsUsage is false")
	}
	// React < 18.3: must register PropertyAccessExpression when `refs` is present.
	legacySettings := map[string]interface{}{"react": map[string]interface{}{"version": "18.2.0"}}
	if listeners := NoStringRefsRule.Run(rule.RuleContext{SourceFile: sfWithRefs, Settings: legacySettings}, nil); listeners[ast.KindPropertyAccessExpression] == nil {
		t.Fatal("expected PropertyAccessExpression listener when checkRefsUsage is true and `refs` is present")
	}
	// File with neither `ref` nor `refs`: returns nil listeners.
	sfPlain := parser.ParseSourceFile(
		ast.SourceFileParseOptions{FileName: "/plain.tsx", PathKey: "/plain.tsx"},
		`export const App = () => <div className="a" />;`,
		core.ScriptKindTSX,
	)
	if listeners := NoStringRefsRule.Run(rule.RuleContext{SourceFile: sfPlain, Settings: legacySettings}, nil); len(listeners) != 0 {
		t.Fatalf("expected 0 listeners when ref and refs are absent, got %d", len(listeners))
	}
}
