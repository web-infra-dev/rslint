package name_replacements

import (
	"fmt"
	"strings"
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNameReplacementCountSaturatesWithoutOverflow(t *testing.T) {
	replacements := make(map[string]bool, 10)
	for index := range 10 {
		replacements[fmt.Sprintf("name%d", index)] = true
	}
	state := &nameReplacements{opts: options{
		replacements: map[string]map[string]bool{"x": replacements},
		allowList:    map[string]bool{},
	}}
	name := strings.Repeat("x_", 18) + "x"
	result := state.nameReplacements(name, 3)
	if result.total != maximumRelevantReplacementCount {
		t.Fatalf("total = %d, want saturated %d", result.total, maximumRelevantReplacementCount)
	}
	if len(result.samples) != 3 {
		t.Fatalf("samples = %d, want 3", len(result.samples))
	}
	message := replacementMessage(name, result, "variable")
	if !strings.Contains(message.Description, "99+ more omitted") {
		t.Fatalf("message does not cap omitted replacements: %q", message.Description)
	}
}

func TestIsUpperFirstUsesFirstJavaScriptCodeUnit(t *testing.T) {
	for _, test := range []struct {
		name  string
		value string
		want  bool
	}{
		{name: "uppercase", value: "Ǆoo", want: true},
		{name: "title case", value: "ǅoo", want: false},
		{name: "lowercase", value: "ǆoo", want: false},
		{name: "astral lowercase letter", value: "𐐨oo", want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := isUpperFirst(test.value); got != test.want {
				t.Fatalf("isUpperFirst(%q) = %t, want %t", test.value, got, test.want)
			}
		})
	}
}

func TestGetOptionsCachedWithoutObservingProgram(t *testing.T) {
	rawProg, sourceFile, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(`const value = 1;`, "file.ts", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	var reads lintprogram.ExternalReadTracker
	p := lintprogram.NewFromCompiler(rawProg).WithExternalReadTracker(&reads)
	ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: sourceFile}, p).
		WithFileCache(&rule.FileCache{Options: &rule.OptionCache{}})

	def := getOptions(ctx, nil)
	if len(def.replacements) == 0 || len(def.ignore) == 0 {
		t.Fatal("defaultOptions was not initialized")
	}
	if allocs := testing.AllocsPerRun(100, func() {
		got := getOptions(ctx, nil)
		if len(got.replacements) != len(def.replacements) {
			t.Fatal("unexpected default options")
		}
	}); allocs != 0 {
		t.Fatalf("default getOptions allocated %v times, want 0", allocs)
	}

	rawOpts := []any{map[string]any{
		"checkProperties": true,
		"allowList":       map[string]any{"err": true},
		"ignore":          []any{`^custom_`},
	}}
	first := getOptions(ctx, rawOpts)
	if !first.checkProperties || !first.allowList["err"] {
		t.Fatal("configured options were not applied")
	}
	if allocs := testing.AllocsPerRun(100, func() {
		got := getOptions(ctx, rawOpts)
		if !got.checkProperties {
			t.Fatal("expected cached options")
		}
	}); allocs != 0 {
		t.Fatalf("warm getOptions allocated %v times, want 0", allocs)
	}

	if reads.ObservedProgram() || reads.ObservedExternalFS() {
		t.Fatalf("getOptions observed Program=%v ExternalFS=%v, want false/false",
			reads.ObservedProgram(), reads.ObservedExternalFS())
	}
}

func BenchmarkNameReplacementsGetOptions(b *testing.B) {
	ctx := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: &rule.OptionCache{}})
	rawOpts := []any{map[string]any{
		"checkProperties": true,
		"allowList":       map[string]any{"err": true},
		"ignore":          []any{`^custom_`},
	}}
	_ = getOptions(ctx, nil)
	_ = getOptions(ctx, rawOpts)

	b.Run("default", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if !getOptions(ctx, nil).checkVariables {
				b.Fatal("unexpected options")
			}
		}
	})
	b.Run("cached", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if !getOptions(ctx, rawOpts).checkProperties {
				b.Fatal("unexpected options")
			}
		}
	})
	b.Run("cached_parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if !getOptions(ctx, rawOpts).checkProperties {
					b.Fatal("unexpected options")
				}
			}
		})
	})
}
