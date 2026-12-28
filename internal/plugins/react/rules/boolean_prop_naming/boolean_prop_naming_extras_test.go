package boolean_prop_naming

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestBooleanPropNamingCyclicAndDiamondTypes(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &BooleanPropNamingRule, []rule_tester.ValidTestCase{
		// Pathological 16-way self-recursive intersection: without visited-set
		// tracking this expands 16^8 ≈ 4.29B times and hangs.
		{
			Code: `
				type A = A & A & A & A & A & A & A & A & A & A & A & A & A & A & A & A;
				function C(props: A) { return <div />; }
			`,
			Tsx:     true,
			Options: map[string]interface{}{"rule": "^(is|has)[A-Z]([A-Za-z0-9]?)+"},
		},
		// Mutual recursive fan-out cycle with valid boolean prop.
		{
			Code: `
				type A = B & B & B & B & { isOk: boolean };
				type B = A & A & A & A;
				function C(props: A) { return <div />; }
			`,
			Tsx:     true,
			Options: map[string]interface{}{"rule": "^(is|has)[A-Z]([A-Za-z0-9]?)+"},
		},
		// Deep diamond DAG with valid prop.
		{
			Code: `
				type T0 = { isEnabled: boolean };
				type T1 = T0 & T0 & T0 & T0;
				type T2 = T1 & T1 & T1 & T1;
				type T3 = T2 & T2 & T2 & T2;
				type T4 = T3 & T3 & T3 & T3;
				type T5 = T4 & T4 & T4 & T4;
				function C(props: T5) { return <div />; }
			`,
			Tsx:     true,
			Options: map[string]interface{}{"rule": "^(is|has)[A-Z]([A-Za-z0-9]?)+"},
		},
	}, []rule_tester.InvalidTestCase{
		// Self-recursive intersection still reports an invalid sibling boolean prop once.
		{
			Code: `
				type A = A & A & A & A & A & A & A & A & { enabled: boolean };
				function C(props: A) { return <div />; }
			`,
			Tsx:     true,
			Options: map[string]interface{}{"rule": "^(is|has)[A-Z]([A-Za-z0-9]?)+"},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "patternMismatch"}},
		},
		// Mutual cycle still reports an invalid boolean prop reachable from the cycle.
		{
			Code: `
				type A = B & B & B & B;
				type B = A & A & A & A & { active: boolean };
				function C(props: A) { return <div />; }
			`,
			Tsx:     true,
			Options: map[string]interface{}{"rule": "^(is|has)[A-Z]([A-Za-z0-9]?)+"},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "patternMismatch"}},
		},
		// Diamond DAG still reports an invalid leaf boolean prop once.
		{
			Code: `
				type T0 = { disabled: boolean };
				type T1 = T0 & T0 & T0 & T0;
				type T2 = T1 & T1 & T1 & T1;
				type T3 = T2 & T2 & T2 & T2;
				type T4 = T3 & T3 & T3 & T3;
				function C(props: T4) { return <div />; }
			`,
			Tsx:     true,
			Options: map[string]interface{}{"rule": "^(is|has)[A-Z]([A-Za-z0-9]?)+"},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "patternMismatch"}},
		},
	})
}

func TestBooleanPropNamingOptionCache(t *testing.T) {
	t.Parallel()
	cache := new(rule.OptionCache)
	opts := []any{map[string]any{"rule": "^(is|has)[A-Z]"}}
	ctx1 := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: cache})
	ctx2 := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: cache})

	first := getOptions(ctx1, opts)
	second := getOptions(ctx2, opts)
	if first.rule == nil || first.rule != second.rule {
		t.Fatal("expected CachedByOptions to reuse compiled regex across files")
	}
	otherCtx := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: new(rule.OptionCache)})
	if other := getOptions(otherCtx, opts); other.rule == first.rule {
		t.Fatal("distinct OptionCaches must not share compiled regex")
	}
}
