package naming_convention

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNamingConventionCachedByEnvironment(t *testing.T) {
	raw, _, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(`const myValue = 1;`, "file.ts", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	p := program.NewFromCompiler(raw)
	env := &rule.RuleEnvironment{}
	ctx := (rule.RuleContext{}).WithProgram(p).WithFileCache(rule.NewFileCacheWithEnvironment("/", env))
	opts := []any{
		map[string]any{
			"selector": "variable",
			"format":   []any{"camelCase"},
			"custom": map[string]any{
				"regex": "^(?!legacy_).*$",
				"match": true,
			},
		},
	}

	first := getParsedNamingOptionsForContext(ctx, opts)
	second := getParsedNamingOptionsForContext(ctx, opts)
	if first != second {
		t.Fatal("same environment and options should reuse parsedNamingOptions")
	}

	unbound := getParsedNamingOptionsForContext(rule.RuleContext{}, opts)
	if unbound == nil || len(unbound.selectors) != 1 {
		t.Fatal("unbound RuleContext must still parse naming-convention options")
	}
}

func BenchmarkNamingConventionOptionsReuse(b *testing.B) {
	raw, sf, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(`const myValue = 1;`, "file.ts", "tsconfig.json")
	if err != nil {
		b.Fatal(err)
	}
	p := program.NewFromCompiler(raw)
	env := &rule.RuleEnvironment{}
	boundCtx := (rule.RuleContext{SourceFile: sf}).WithProgram(p).WithFileCache(rule.NewFileCacheWithEnvironment("/", env))
	opts := []any{
		map[string]any{
			"selector": "variable",
			"format":   []any{"camelCase"},
			"filter": map[string]any{
				"regex": "^[a-zA-Z0-9]+$",
				"match": true,
			},
			"custom": map[string]any{
				"regex": "^(?!deprecated).*$",
				"match": true,
			},
		},
	}

	b.Run("environment_bound", func(b *testing.B) {
		_ = getParsedNamingOptionsForContext(boundCtx, opts)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if getParsedNamingOptionsForContext(boundCtx, opts) == nil {
				b.Fatal("nil options")
			}
		}
	})
}
