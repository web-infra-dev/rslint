package default_case

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/rule"
)

func TestDefaultCaseOptionsCache(t *testing.T) {
	t.Parallel()

	optionCache := &rule.OptionCache{}
	fc1 := rule.NewFileCache()
	fc1.Options = optionCache
	fc2 := rule.NewFileCache()
	fc2.Options = optionCache

	if got := getOptions(rule.RuleContext{}.WithFileCache(fc1), nil); got.commentPattern != defaultCommentPattern {
		t.Fatal("expected empty options to reuse defaultCommentPattern")
	}

	opts := []any{map[string]any{"commentPattern": `^skip\sdefault$`}}
	first := getOptions(rule.RuleContext{}.WithFileCache(fc1), opts)
	second := getOptions(rule.RuleContext{}.WithFileCache(fc2), opts)
	if first.commentPattern == nil || first.commentPattern == defaultCommentPattern {
		t.Fatal("expected custom commentPattern to compile")
	}
	if first.commentPattern != second.commentPattern {
		t.Fatal("expected CachedByOptions to reuse compiled commentPattern across files")
	}
}
