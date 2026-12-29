package prefer_template

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPreferTemplateExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&PreferTemplateRule,
		[]rule_tester.ValidTestCase{
			{Code: `const s = 'hello';`},
			{Code: "const s = `hello ${name}`;"},
		},
		[]rule_tester.InvalidTestCase{
			// Nested `+` chains preserve comments and trivia around `+`.
			{
				Code:   `var x = 'a' + ('b' + 'c') /* keep */ + d;`,
				Output: []string{"var x = `a` + `b` + `c${ /* keep */  d}`;"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedStringConcatenation", Line: 1, Column: 9},
				},
			},
			{
				Code:   `var x = ('a' + b) /* keep */ + 'c';`,
				Output: []string{"var x = `a${  b /* keep */  }c`;"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedStringConcatenation", Line: 1, Column: 9},
				},
			},
			{
				Code:   `var x = ('a' + 'b') /* keep */ + 'c' + d;`,
				Output: []string{"var x = `a` + `b` /* keep */ + `c${  d}`;"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedStringConcatenation", Line: 1, Column: 9},
				},
			},
		},
	)
}

func TestPreferTemplateNilAndEmptyTemplateSpansNoPanic(t *testing.T) {
	t.Parallel()

	if startsWithTemplateCurly(nil) {
		t.Fatal("startsWithTemplateCurly(nil) = true, want false")
	}
	if endsWithTemplateCurly(nil) {
		t.Fatal("endsWithTemplateCurly(nil) = true, want false")
	}

	// Parser-recovered malformed template expression or empty spans must not panic.
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/malformed.ts",
		PathKey:  "/malformed.ts",
	}, "const x = `a${` + b;", core.ScriptKindTS)
	var listeners = PreferTemplateRule.Run(rule.RuleContext{SourceFile: sf}.WithReporter(PreferTemplateRule.Name, rule.SeverityError, func(rule.RuleDiagnostic) {}), nil)
	var walk func(*ast.Node)
	walk = func(n *ast.Node) {
		if fn := listeners[n.Kind]; fn != nil {
			fn(n)
		}
		if n.Kind == ast.KindTemplateExpression {
			_ = startsWithTemplateCurly(n)
			_ = endsWithTemplateCurly(n)
		}
		n.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}
	walk(sf.AsNode())
}

func TestPreferTemplateListenerGate(t *testing.T) {
	t.Parallel()

	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/no-plus.ts",
		PathKey:  "/no-plus.ts",
	}, "const a = 'hello'; const b = `world`;", core.ScriptKindTS)
	if listeners := PreferTemplateRule.Run(rule.RuleContext{SourceFile: sf}, nil); len(listeners) != 0 {
		t.Fatalf("without '+': expected 0 listeners, got %d", len(listeners))
	}
}
