package no_internal_modules

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/rule"
)

func TestNoInternalModulesOptionCacheReuse(t *testing.T) {
	sharedCache := &rule.FileCache{Options: new(rule.OptionCache)}
	ctx := (rule.RuleContext{}).WithFileCache(sharedCache)
	opts := []any{map[string]any{"forbid": []any{"**/internal/*", "plugin{1,2}/**"}}}

	first := getCompiledOptions(ctx, opts)
	second := getCompiledOptions(ctx, opts)
	if first != second {
		t.Fatal("same OptionCache and options slice should reuse compiledOptions")
	}
	if !first.forbid || len(first.patterns) != 2 {
		t.Fatalf("unexpected compiled options: forbid=%v len(patterns)=%d", first.forbid, len(first.patterns))
	}
	for i := range first.patterns {
		if first.patterns[i] == nil || first.patterns[i] != second.patterns[i] {
			t.Fatalf("pattern[%d] was not reused from OptionCache", i)
		}
	}
	if !first.patterns[0].Test("a/internal/b") || !first.patterns[1].Test("plugin2/file") {
		t.Fatal("cached compiled patterns failed expected glob matches")
	}

	otherCtx := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: new(rule.OptionCache)})
	other := getCompiledOptions(otherCtx, opts)
	if other == first {
		t.Fatal("different OptionCaches must not share compiledOptions")
	}
	for i := range first.patterns {
		if other.patterns[i] == first.patterns[i] {
			t.Fatalf("different OptionCaches must not share pattern[%d] matcher", i)
		}
	}

	uncachedFirst := getCompiledOptions(rule.RuleContext{}, opts)
	uncachedSecond := getCompiledOptions(rule.RuleContext{}, opts)
	if uncachedFirst == uncachedSecond {
		t.Fatal("uncached contexts must not share compiledOptions")
	}

	if got := getCompiledOptions(ctx, nil); got != defaultOptions {
		t.Fatal("nil options should return shared defaultOptions")
	}
	if got := getCompiledOptions(ctx, []any{}); got != defaultOptions {
		t.Fatal("empty options should return shared defaultOptions")
	}
	if len(NoInternalModulesRule.Run(ctx, opts)) == 0 {
		t.Fatal("expected listeners on cached run")
	}
}
