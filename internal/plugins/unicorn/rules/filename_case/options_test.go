package filename_case

import (
	"slices"
	"testing"

	"github.com/web-infra-dev/rslint/internal/rule"
)

func TestParseOptionsUsesCanonicalCasesOrder(t *testing.T) {
	opts := parseOptions([]any{map[string]any{"cases": map[string]any{
		"snakeCase": true,
		"kebabCase": true,
	}}})
	got := make([]string, opts.caseCount)
	for index, configuredCase := range opts.selectedCases() {
		got[index] = configuredCase.key
	}
	want := []string{"kebabCase", "snakeCase"}
	if !slices.Equal(got, want) {
		t.Fatalf("selected cases = %v, want %v", got, want)
	}
}

func TestGetOptionsCachedAndZeroAlloc(t *testing.T) {
	ctx := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: &rule.OptionCache{}})
	if got := getOptions(ctx, nil); got != &defaultOptions {
		t.Fatal("empty options should return package-level defaultOptions")
	}
	if allocs := testing.AllocsPerRun(100, func() {
		if getOptions(ctx, nil) != &defaultOptions {
			t.Fatal("expected defaultOptions")
		}
	}); allocs != 0 {
		t.Fatalf("default getOptions allocated %v times, want 0", allocs)
	}

	raw := []any{map[string]any{
		"case":   "camelCase",
		"ignore": []any{`^README\.md$`, `\.spec\.ts$`},
	}}
	first := getOptions(ctx, raw)
	second := getOptions(ctx, raw)
	if first != second {
		t.Fatal("same OptionCache should reuse parsed filename-case options")
	}
	if len(first.ignores) != 2 {
		t.Fatalf("compiled ignores = %d, want 2", len(first.ignores))
	}
	otherCtx := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: &rule.OptionCache{}})
	if getOptions(otherCtx, raw) == first {
		t.Fatal("different OptionCaches must not share parsed options")
	}
	if allocs := testing.AllocsPerRun(100, func() {
		if getOptions(ctx, raw) != first {
			t.Fatal("expected cached options")
		}
	}); allocs != 0 {
		t.Fatalf("warm getOptions allocated %v times, want 0", allocs)
	}
}

func BenchmarkFilenameCaseGetOptions(b *testing.B) {
	ctx := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: &rule.OptionCache{}})
	raw := []any{map[string]any{
		"case":   "kebabCase",
		"ignore": []any{`^README\.md$`, `\.spec\.ts$`},
	}}
	first := getOptions(ctx, raw)

	b.Run("default", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if getOptions(ctx, nil) != &defaultOptions {
				b.Fatal("unexpected options")
			}
		}
	})
	b.Run("cached", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if getOptions(ctx, raw) != first {
				b.Fatal("unexpected options")
			}
		}
	})
	b.Run("cached_parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if getOptions(ctx, raw) != first {
					b.Fatal("unexpected options")
				}
			}
		})
	})
}
