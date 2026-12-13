package ban_ts_comment

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/rule"
)

func TestBanTsCommentCachedByRuleSet(t *testing.T) {
	ctx := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: new(rule.OptionCache)})
	opts := []any{
		map[string]any{
			"ts-expect-error": map[string]any{
				"descriptionFormat": "^: TS\\d+ .+$",
			},
		},
	}

	first := getParsedBanTsCommentOptions(ctx, opts)
	second := getParsedBanTsCommentOptions(ctx, opts)
	if first != second {
		t.Fatal("same rule set and options should reuse parsedBanTsCommentOptions")
	}
	if allocs := testing.AllocsPerRun(100, func() {
		if getParsedBanTsCommentOptions(ctx, opts) != first {
			t.Fatal("expected cached parsedBanTsCommentOptions")
		}
	}); allocs != 0 {
		t.Fatalf("expected 0 B / 0 allocs on warm option lookup, got %v", allocs)
	}

	otherCtx := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: new(rule.OptionCache)})
	if getParsedBanTsCommentOptions(otherCtx, opts) == first {
		t.Fatal("different rule sets must not share parsedBanTsCommentOptions")
	}
}
