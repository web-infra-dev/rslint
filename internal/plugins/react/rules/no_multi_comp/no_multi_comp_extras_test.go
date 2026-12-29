package no_multi_comp

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoMultiCompAssignmentName(t *testing.T) {
	// Checked against eslint-plugin-react v7.37.5: an identifier assignment
	// uses the binding's name even when its function expression has a name.
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoMultiCompRule, []rule_tester.ValidTestCase{
		{Code: `
        var helper;
        helper = function NamedComp() { return <div /> }
        class App extends React.Component { render() { return <div /> } }
      `, Tsx: true},
		// Parenthesized outer function / shorthand method / computed lowercase key with param
		// must not be misclassified as a second component.
		{Code: `
        var foo;
        foo = (function() { return () => <div />; });
        class App extends React.Component { render() { return <div /> } }
      `, Tsx: true},
		{Code: `
        const obj = { foo() { return () => <div />; } };
        class App extends React.Component { render() { return <div /> } }
      `, Tsx: true},
		{Code: `
        const bar = 'x';
        const obj = { [bar]: (x) => <div /> };
        class App extends React.Component { render() { return <div /> } }
      `, Tsx: true},
		// File-level @jsx pragma overrides default React pragma.
		{Code: `
        /** @jsx Preact.h */
        class A extends React.Component { render() { return <div /> } }
        class B extends React.Component { render() { return <div /> } }
      `, Tsx: true},
		// Uninitialized first var before conditional var JSX must not turn helper into a component.
		{Code: `
        function App() { return <main />; }
        function GetTag(flag) {
          var el;
          if (flag) {
            var el = <div />;
            return el.type;
          }
          return el;
        }
      `, Tsx: true},
	}, []rule_tester.InvalidTestCase{
		{
			Code: `
        /** @jsx Preact.h */
        class A extends Preact.Component { render() { return <div /> } }
        class B extends Preact.Component { render() { return <div /> } }
      `,
			Tsx:      true,
			Settings: map[string]interface{}{"react": map[string]interface{}{"pragma": "Other"}},
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: onlyOne, Line: 4}},
		},
	})
}

func TestNoMultiCompIgnoreStatelessExtras(t *testing.T) {
	ignoreStateless := []interface{}{map[string]interface{}{"ignoreStateless": true}}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoMultiCompRule, []rule_tester.ValidTestCase{
		// Multiple stateless components (functions, arrows, memo/forwardRef wrappers, object shorthand methods)
		// alongside a single class component stay valid when ignoreStateless is true.
		{
			Code: `
				import React from 'react';
				function One() { return <div />; }
				const Two = () => <span />;
				const Three = React.memo(() => <p />);
				const Four = React.forwardRef((props, ref) => <div ref={ref} />);
				const Views = { Five() { return <section />; } };
				class OnlyClass extends React.Component { render() { return <main />; } }
			`,
			Tsx:     true,
			Options: ignoreStateless,
		},
	}, []rule_tester.InvalidTestCase{
		// Multiple stateless components do not interfere with reporting a second class component.
		{
			Code: `
				import React from 'react';
				const Stateless = React.memo(() => <div />);
				class First extends React.Component { render() { return <div />; } }
				class Second extends React.Component { render() { return <span />; } }
			`,
			Tsx:     true,
			Options: ignoreStateless,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: onlyOne, Line: 5}},
		},
		// Class component + createReactClass component reports the second stateful component while ignoring stateless ones.
		{
			Code: `
				import React from 'react';
				function HelperComp() { return <div />; }
				class First extends React.Component { render() { return <div />; } }
				const Second = createReactClass({ render() { return <span />; } });
			`,
			Tsx:     true,
			Options: ignoreStateless,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: onlyOne, Line: 5}},
		},
	})
}

func BenchmarkNoMultiCompSingleRuleWithHelpers(b *testing.B) {
	for _, n := range []int{32, 256} {
		var src strings.Builder
		src.WriteString("export function Panel() { return <div/>; }\n")
		for i := range n {
			fmt.Fprintf(&src, "function helper%d(x: number) { return x + %d; }\n", i, i)
		}
		sf := parser.ParseSourceFile(
			ast.SourceFileParseOptions{FileName: "/panel.tsx", PathKey: "/panel.tsx"},
			src.String(),
			core.ScriptKindTSX,
		)
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			base := (rule.RuleContext{SourceFile: sf}).WithReporter(
				"react/no-multi-comp",
				rule.SeverityWarning,
				func(rule.RuleDiagnostic) {
					b.Fatal("unexpected diagnostic")
				},
			)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				ctx := base.WithFileCache(rule.NewFileCache())
				NoMultiCompRule.Run(ctx, nil)
			}
		})
	}
}
