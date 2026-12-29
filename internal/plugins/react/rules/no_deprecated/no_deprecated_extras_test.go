package no_deprecated

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoDeprecatedFileGateAndCustomPragma(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoDeprecatedRule, []rule_tester.ValidTestCase{
		{Code: `import { useState } from 'react'; export const App = () => { const [n] = useState(0); return <div>{n}</div>; };`, Tsx: true},
	}, []rule_tester.InvalidTestCase{
		{
			Code:   `/** @jsx Preact.h */ Preact.createClass({});`,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "deprecated"}},
		},
		{
			Code:   `class C extends React.Component { componentWillMount() {} }`,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "deprecated"}},
		},
		{
			Code:   `import { renderToNodeStream } from 'react-dom/server';`,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "deprecated"}},
		},
		{
			Code:   `React.addons.classSet({});`,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "deprecated"}},
		},
	})

	sfClean := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/modern.tsx", PathKey: "/modern.tsx"}, `import { useState } from 'react'; export const App = () => <div />;`, core.ScriptKindTSX)
	if listeners := NoDeprecatedRule.Run(rule.RuleContext{SourceFile: sfClean}, nil); len(listeners) != 0 {
		t.Fatalf("expected 0 listeners on modern functional TSX without deprecated APIs, got %d", len(listeners))
	}
	sfAPIOnly := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/api.tsx", PathKey: "/api.tsx"}, `ReactDOM.render(<App />, root);`, core.ScriptKindTSX)
	if listeners := NoDeprecatedRule.Run(rule.RuleContext{SourceFile: sfAPIOnly}, nil); listeners[ast.KindObjectLiteralExpression] != nil {
		t.Fatal("expected ObjectLiteralExpression listener to be skipped when no lifecycle names appear")
	}
}
