package rule

import "testing"

func TestCachedByOptionsIdentity(t *testing.T) {
	ctx := (RuleContext{}).WithFileCache(&FileCache{Options: new(OptionCache)})
	type one int
	type two int
	options := []any{"first", "second", "third"}
	if CachedByOptions(ctx, options[:1], func() one { return 1 }) != 1 ||
		CachedByOptions(ctx, options[:1], func() two { return 2 }) != 2 ||
		CachedByOptions(ctx, options[:2], func() one { return 3 }) != 3 ||
		CachedByOptions(ctx, options, func() one { return 4 }) != 4 ||
		CachedByOptions(ctx, options[:2], func() two { return 5 }) != 5 ||
		CachedByOptions(ctx, options[:1], func() one { return 6 }) != 1 {
		t.Fatal("rule type, option identity or slice length was lost")
	}
}
