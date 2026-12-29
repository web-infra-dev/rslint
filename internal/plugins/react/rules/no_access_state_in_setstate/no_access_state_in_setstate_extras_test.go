package no_access_state_in_setstate

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoAccessStateInSetstateGateAndGuards(t *testing.T) {
	// Verify file-level gate preserves private #setState/#state and Unicode escapes,
	// and len(vars)/len(methods) guards preserve reporting once tracked.
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoAccessStateInSetstateRule, []rule_tester.ValidTestCase{
		{Code: `export function Functional() { return <div />; }`, Tsx: true},
		{Code: `class C extends React.Component { m() { this.setState({ a: 1 }); } }`, Tsx: true},
	}, []rule_tester.InvalidTestCase{
		{
			Code: `
				class C extends React.Component {
					#setState(x: any) {}
					#state = { n: 0 };
					m() { this.#setState({ n: this.#state.n + 1 }); }
				}
			`,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useCallback"}},
		},
		{
			Code: `
				class C extends React.Component {
					m() { this.set\u0053tate({ n: this.st\u0061te.n + 1 }); }
				}
			`,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useCallback"}},
		},
		{
			Code: `
				class C extends React.Component {
					m() {
						const { state } = this;
						this.setState({ n: state.n + 1 });
					}
				}
			`,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useCallback"}},
		},
	})

	// Files without `setState` must return nil listeners from Run.
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/no_setstate.tsx", PathKey: "/no_setstate.tsx"}, `export const App = () => <div />;`, core.ScriptKindTSX)
	if listeners := NoAccessStateInSetstateRule.Run(rule.RuleContext{SourceFile: sf}, nil); len(listeners) != 0 {
		t.Fatalf("expected 0 listeners when setState is absent, got %d", len(listeners))
	}
}
