package jsx_handler_names

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

// Configured patterns preserve minimatch negation and expansion semantics.
func TestJsxHandlerNamesRuleMinimatchPatterns(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &JsxHandlerNamesRule, []rule_tester.ValidTestCase{
		{
			Code:    `<WidgetModern onClick={bad} />;`,
			Tsx:     true,
			Options: map[string]interface{}{"checkLocalVariables": true, "ignoreComponentNames": []interface{}{"Widget!(Legacy)"}},
		},
		{
			Code:    `<Widget2 onClick={bad} />;`,
			Tsx:     true,
			Options: map[string]interface{}{"checkLocalVariables": true, "ignoreComponentNames": []interface{}{"Widget{1..3}"}},
		},
	}, []rule_tester.InvalidTestCase{
		{
			Code:    `<WidgetLegacy onClick={bad} />;`,
			Tsx:     true,
			Options: map[string]interface{}{"checkLocalVariables": true, "ignoreComponentNames": []interface{}{"Widget!(Legacy)"}},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "badHandlerName"}},
		},
	})
}

func TestJsxHandlerNamesOptionCache(t *testing.T) {
	t.Parallel()
	if got := getOptions(rule.RuleContext{}, nil); got.eventHandlerRegex != defaultOptions.eventHandlerRegex {
		t.Fatal("expected default options to reuse precompiled regex singleton")
	}
	cache := new(rule.OptionCache)
	opts := []any{map[string]any{"eventHandlerPrefix": "on", "eventHandlerPropPrefix": "prop"}}
	ctx1 := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: cache})
	ctx2 := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: cache})
	first := getOptions(ctx1, opts)
	second := getOptions(ctx2, opts)
	if first.eventHandlerRegex == nil || first.eventHandlerRegex != second.eventHandlerRegex {
		t.Fatal("expected CachedByOptions to reuse compiled eventHandlerRegex across files")
	}
	if listeners := JsxHandlerNamesRule.Run(ctx1, []any{map[string]any{"eventHandlerPrefix": false, "eventHandlerPropPrefix": false}}); len(listeners) != 0 {
		t.Fatalf("expected 0 listeners when both prefixes disabled, got %d", len(listeners))
	}
}
