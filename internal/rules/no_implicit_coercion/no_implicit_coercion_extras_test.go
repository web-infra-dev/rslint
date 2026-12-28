package no_implicit_coercion

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoImplicitCoercionConditionalListeners(t *testing.T) {
	t.Parallel()

	optionCache := &rule.OptionCache{}
	binaryExitKey := rule.ListenerOnExit(ast.KindBinaryExpression)

	cases := []struct {
		name         string
		options      []any
		wantUnary    bool
		wantBinary   bool
		wantTemplate bool
	}{
		{
			name:         "default options omit TemplateExpression",
			options:      nil,
			wantUnary:    true,
			wantBinary:   true,
			wantTemplate: false,
		},
		{
			name:         "all categories disabled returns no listeners",
			options:      []any{map[string]any{"boolean": false, "number": false, "string": false}},
			wantUnary:    false,
			wantBinary:   false,
			wantTemplate: false,
		},
		{
			name:         "only disallowTemplateShorthand registers only TemplateExpression",
			options:      []any{map[string]any{"boolean": false, "number": false, "string": false, "disallowTemplateShorthand": true}},
			wantUnary:    false,
			wantBinary:   false,
			wantTemplate: true,
		},
		{
			name:         "only boolean registers only PrefixUnaryExpression",
			options:      []any{map[string]any{"number": false, "string": false}},
			wantUnary:    true,
			wantBinary:   false,
			wantTemplate: false,
		},
		{
			name:         "only string registers only BinaryExpression",
			options:      []any{map[string]any{"boolean": false, "number": false}},
			wantUnary:    false,
			wantBinary:   true,
			wantTemplate: false,
		},
		{
			name:         "boolean disabled with unary number operators allowed omits PrefixUnaryExpression",
			options:      []any{map[string]any{"boolean": false, "allow": []any{"+", "- -"}}},
			wantUnary:    false,
			wantBinary:   true,
			wantTemplate: false,
		},
		{
			name:         "binary operators allowed omits BinaryExpression",
			options:      []any{map[string]any{"allow": []any{"+", "*", "-"}}},
			wantUnary:    true,
			wantBinary:   false,
			wantTemplate: false,
		},
		{
			name:         "all unary and binary operators allowed keeps only TemplateExpression",
			options:      []any{map[string]any{"allow": []any{"!!", "~", "+", "- -", "*", "-"}, "disallowTemplateShorthand": true}},
			wantUnary:    false,
			wantBinary:   false,
			wantTemplate: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fc := rule.NewFileCache()
			fc.Options = optionCache
			ctx := rule.RuleContext{}.WithFileCache(fc)
			listeners := NoImplicitCoercionRule.Run(ctx, tc.options)
			if got := listeners[ast.KindPrefixUnaryExpression] != nil; got != tc.wantUnary {
				t.Errorf("unary listener registered = %v, want %v", got, tc.wantUnary)
			}
			if got := listeners[binaryExitKey] != nil; got != tc.wantBinary {
				t.Errorf("binary listener registered = %v, want %v", got, tc.wantBinary)
			}
			if got := listeners[ast.KindTemplateExpression] != nil; got != tc.wantTemplate {
				t.Errorf("template listener registered = %v, want %v", got, tc.wantTemplate)
			}
		})
	}
}

func TestNoImplicitCoercionOptionsCombinations(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoImplicitCoercionRule,
		[]rule_tester.ValidTestCase{
			// Allowing "+" disables both unary +foo and binary "" + foo / foo += "".
			{Code: `+foo; "" + foo; foo += "";`, Options: []any{map[string]any{"allow": []any{"+"}}}},
			// All categories disabled produces no diagnostics even for template shorthand.
			{Code: "!!foo; ~foo.indexOf(1); +foo; -(-foo); 1 * foo; foo - 0; '' + foo; `${foo}`;", Options: []any{map[string]any{"boolean": false, "number": false, "string": false}}},
		},
		[]rule_tester.InvalidTestCase{
			// Disabling boolean and allowing "+" and "- -" still flags binary "*" and "-".
			{
				Code:    `!!foo; +foo; -(-foo); 1 * foo; foo - 0;`,
				Options: []any{map[string]any{"boolean": false, "allow": []any{"+", "- -"}}},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion",
						Line:      1,
						Column:    23,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `!!foo; +foo; -(-foo); Number(foo); foo - 0;`},
						},
					},
					{
						MessageId: "implicitCoercion",
						Line:      1,
						Column:    32,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: `!!foo; +foo; -(-foo); 1 * foo; Number(foo);`},
						},
					},
				},
			},
			// Template shorthand alone reports only `${foo}`.
			{
				Code:    "!!foo; +foo; '' + foo; `${foo}`;",
				Options: []any{map[string]any{"boolean": false, "number": false, "string": false, "disallowTemplateShorthand": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "implicitCoercion",
						Line:      1,
						Column:    24,
						Suggestions: []rule_tester.InvalidTestCaseSuggestion{
							{MessageId: "useRecommendation", Output: "!!foo; +foo; '' + foo; String(foo);"},
						},
					},
				},
			},
		},
	)
}
