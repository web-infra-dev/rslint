package prefer_stateless_function

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPreferStatelessFunctionExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PreferStatelessFunctionRule, nil, []rule_tester.InvalidTestCase{
		// A literal superclass key identifies a React component.
		{
			Code: `
        class Foo extends React['Component'] {
          render() {
            return <div>{this.props.foo}</div>;
          }
        }
      `,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "componentShouldBePure", Line: 2, Column: 9},
			},
		},
	})

	// Files without Component/PureComponent/createReactClass must skip listeners and pre-walk.
	sfPlain := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/plain.tsx", PathKey: "/plain.tsx"}, `export const App = () => <div />;`, core.ScriptKindTSX)
	if listeners := PreferStatelessFunctionRule.Run(rule.RuleContext{SourceFile: sfPlain}, nil); len(listeners) != 0 {
		t.Fatalf("expected 0 listeners for functional-only file, got %d", len(listeners))
	}
	// ES6 class file without createReactClass must skip ObjectLiteralExpression listener.
	sfClass := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/cls.tsx", PathKey: "/cls.tsx"}, `class C extends React.Component { render() { return <div />; } }`, core.ScriptKindTSX)
	if listeners := PreferStatelessFunctionRule.Run(rule.RuleContext{SourceFile: sfClass}, nil); listeners[ast.KindObjectLiteralExpression] != nil {
		t.Fatal("expected ObjectLiteralExpression listener to be skipped when createReactClass is absent")
	}
}
