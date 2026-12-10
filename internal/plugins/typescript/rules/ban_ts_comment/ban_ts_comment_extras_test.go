package ban_ts_comment

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestBanTsCommentCachedByEnvironment(t *testing.T) {
	raw, _, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(`// @ts-expect-error: TS1234 valid reason`, "file.ts", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	p := program.NewFromCompiler(raw)
	env := &rule.RuleEnvironment{}
	ctx := (rule.RuleContext{}).WithProgram(p).WithFileCache(rule.NewFileCacheWithEnvironment("/", env))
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
		t.Fatal("same environment and options should reuse parsedBanTsCommentOptions")
	}
	if allocs := testing.AllocsPerRun(100, func() {
		if getParsedBanTsCommentOptions(ctx, opts) != first {
			t.Fatal("expected cached parsedBanTsCommentOptions")
		}
	}); allocs != 0 {
		t.Fatalf("expected 0 B / 0 allocs on warm environment option lookup, got %v", allocs)
	}

	otherEnvCtx := (rule.RuleContext{}).WithProgram(p).WithFileCache(rule.NewFileCacheWithEnvironment("/", &rule.RuleEnvironment{}))
	if getParsedBanTsCommentOptions(otherEnvCtx, opts) == first {
		t.Fatal("different environments must not share parsedBanTsCommentOptions")
	}
}
