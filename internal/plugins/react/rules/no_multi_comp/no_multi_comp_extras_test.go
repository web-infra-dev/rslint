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
	}, nil)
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
