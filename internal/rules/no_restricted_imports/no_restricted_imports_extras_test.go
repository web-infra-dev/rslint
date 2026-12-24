package no_restricted_imports

import (
	"strconv"
	"strings"
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func patternsOption(patterns ...interface{}) []interface{} {
	return []interface{}{map[string]interface{}{"patterns": patterns}}
}

func groupOption(group ...interface{}) []interface{} {
	return patternsOption(map[string]interface{}{"group": group})
}

// Rslint-specific regressions for gitignore-style patterns, which ESLint
// matches with the npm package ignore. Expectations are checked against ESLint
// v10.16.0 (`ignore` 5.3.2).
func TestNoRestrictedImportsExtras(t *testing.T) {
	patternsError := []rule_tester.InvalidTestCaseError{{MessageId: "patterns", Line: 1, Column: 1}}

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoRestrictedImportsRule,
		[]rule_tester.ValidTestCase{
			// --- Trailing "/**" matches entries inside a directory, not the directory itself ---
			{Code: `import x from 'shared/lib';`, Options: patternsOption("shared/lib/**")},
			{Code: `import x from 'a/b';`, Options: groupOption("a/**/b/**")},

			// --- Trailing "/" matches directories only ---
			{Code: `import x from 'shared/lib';`, Options: groupOption("shared/lib/**/")},
			{Code: `import x from 'shared/lib';`, Options: groupOption("shared/*/", "!shared/lib/**")},
			{Code: `import x from 'lib';`, Options: patternsOption("lib/")},

			// --- An import path ending in "/" is the directory itself ---
			{Code: `import x from 'shared/';`, Options: patternsOption("shared/*")},

			// --- Separators in the import source are kept as written ---
			{Code: `import x from '/';`, Options: groupOption("/*")},
			{Code: `import x from 'shared/lib//';`, Options: groupOption("shared/lib/*")},

			// --- A negation re-includes a directory that is not inside an excluded one ---
			{Code: `import x from 'shared/lib';`, Options: groupOption("shared/*", "!shared/lib")},

			// --- UTF-16 code-unit matching for character classes and '?' ---
			{Code: `import x from 'pkg/😀';`, Options: groupOption("pkg/[!😀]")},
			{Code: `import x from 'pkg/😀';`, Options: groupOption("pkg/[😀]")},
			{Code: `import x from 'pkg/😀';`, Options: groupOption("pkg/?")},

			// --- Malformed bracket classes match nothing ---
			{Code: `import x from 'pkg/a';`, Options: groupOption("pkg/[!]")},
			{Code: `import x from 'pkg/a';`, Options: groupOption("pkg/[^]")},
			{Code: `import x from 'pkg/[abc';`, Options: groupOption("pkg/[abc")},
			{Code: `import x from 'pkg/[a/';`, Options: groupOption("pkg/[a/")},
			{Code: `import x from 'pkg/[a/x';`, Options: groupOption("pkg/[a/")},
			{Code: `import x from 'pkg/[z-a]';`, Options: groupOption("pkg/[z-a]")},
			{Code: `import x from 'pkg/beta';`, Options: groupOption(`pkg/[a\-z-a]*`)},
			{Code: `import x from 'pkg/-.js';`, Options: groupOption("pkg/[!- ]*")},
			{Code: `import x from 'pkg/ .js';`, Options: groupOption("pkg/[!- ]*")},
			{Code: `import x from 'pkg/Apple';`, Options: groupOption("pkg/[!- a]*")},
			{Code: `import x from 'pkg/Apple';`, Options: groupOption("pkg/[! a-]*")},
			{Code: `import x from 'pkg/-private';`, Options: groupOption(`pkg/[!]a\-z]*`)},
			{Code: `import x from 'pkg/-private';`, Options: groupOption("pkg/[!]az-]*")},
			{Code: `import x from 'pkg/1]';`, Options: groupOption("pkg/[!][:digit:]]*")},
			{Code: `import x from 'pkg/1]';`, Options: groupOption("pkg/[!]0-9]*")},
		},
		[]rule_tester.InvalidTestCase{
			// --- Trailing "/**" matches entries inside a directory ---
			{Code: `import x from 'shared/lib/internal';`, Options: patternsOption("shared/lib/**"), Errors: patternsError},
			{Code: `import x from 'shared/lib/a/b';`, Options: groupOption("shared/lib/**"), Errors: patternsError},
			{Code: `import x from 'a/b/c';`, Options: groupOption("a/**/b/**"), Errors: patternsError},
			{Code: `import x from 'foo';`, Options: patternsOption("**"), Errors: patternsError},

			// --- Trailing "/" matches directories and everything inside them ---
			{Code: `import x from 'shared/lib/';`, Options: groupOption("shared/lib/**/"), Errors: patternsError},
			{Code: `import x from 'shared/lib/x';`, Options: groupOption("shared/lib/**/"), Errors: patternsError},
			{Code: `import x from 'shared/lib/';`, Options: groupOption("shared/*/", "!shared/lib/**"), Errors: patternsError},
			{Code: `import x from 'lib/x';`, Options: patternsOption("lib/"), Errors: patternsError},
			{Code: `import x from 'a/lib/';`, Options: patternsOption("lib/"), Errors: patternsError},

			// --- "*" and "**" also match empty: zero characters, zero directories ---
			{Code: `import x from 'shared/lib/internal';`, Options: groupOption("shared/lib*/**/"), Errors: patternsError},
			{Code: `import x from 'shared/lib';`, Options: groupOption("shared/**/**/"), Errors: patternsError},

			// --- The root directory of an absolute import is a parent directory ---
			{Code: `import x from '/index.js';`, Options: patternsOption("**/"), Errors: patternsError},

			// --- Separators in the import source are kept as written ---
			{Code: `import x from '/';`, Options: groupOption("**"), Errors: patternsError},
			{Code: `import x from 'shared/lib//';`, Options: groupOption("shared/lib/**"), Errors: patternsError},

			// --- A negation cannot re-include a path inside an excluded directory ---
			{Code: `import x from 'foo/bar';`, Options: groupOption("foo", "!foo/bar"), Errors: patternsError},
			{Code: `import x from 'shared/lib/x';`, Options: groupOption("shared/*/", "!shared/lib/**"), Errors: patternsError},

			// --- UTF-16 code-unit matching for '?' ---
			{Code: `import x from 'pkg/😀';`, Options: groupOption("pkg/??"), Errors: patternsError},

			// --- Escaped '[' matches a literal bracket ---
			{Code: `import x from 'pkg/[abc';`, Options: groupOption(`pkg/\[abc`), Errors: patternsError},

			// --- Negated class with leading hyphen matches like trailing hyphen ---
			{Code: `import x from 'pkg/[!- ].js';`, Options: groupOption("pkg/[!- ]*"), Errors: patternsError},
			{Code: `import x from 'pkg/[!- ].js';`, Options: groupOption("pkg/[! -]*"), Errors: patternsError},
			{Code: `import x from 'pkg/a.js';`, Options: groupOption("pkg/[!- ]*"), Errors: patternsError},
			{Code: `import x from 'pkg/banana';`, Options: groupOption("pkg/[!- a]*"), Errors: patternsError},
			{Code: `import x from 'pkg/Apple';`, Options: groupOption("pkg/[!-z]*"), Errors: patternsError},
			{Code: `import x from 'pkg/beta';`, Options: groupOption(`pkg/[!]a\-z]*`), Errors: patternsError},
			{Code: `import x from 'pkg/a]';`, Options: groupOption("pkg/[!][:digit:]]*"), Errors: patternsError},
			{Code: `import x from 'pkg/1';`, Options: groupOption("pkg/[[:digit:]]*"), Errors: patternsError},
		},
	)
}

func TestEngineCachedByOptionsWithoutObservingProgram(t *testing.T) {
	raw, _, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(`import x from 'shared/lib/internal';`, "file.ts", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	var reads program.ExternalReadTracker
	p := program.NewFromCompiler(raw).WithExternalReadTracker(&reads)
	cache := &rule.OptionCache{}
	ctx := program.BindContext(rule.RuleContext{}, p).WithFileCache(&rule.FileCache{Options: cache})
	opts := groupOption("shared/lib/**")

	if empty := NewEngineForContext(ctx, "no-restricted-imports", nil); empty != emptyEngine || empty.IsActive() {
		t.Fatal("empty options should return shared inactive emptyEngine")
	}

	first := NewEngineForContext(ctx, "no-restricted-imports", opts)
	second := NewEngineForContext(ctx, "no-restricted-imports", opts)
	if first != second {
		t.Fatal("same OptionCache and options should reuse compiled Engine")
	}

	otherRule := NewEngineForContext(ctx, "@typescript-eslint/no-restricted-imports", opts)
	if otherRule == first {
		t.Fatal("different rule names in the same OptionCache must not collide")
	}

	otherCacheCtx := program.BindContext(rule.RuleContext{}, p).WithFileCache(&rule.FileCache{Options: &rule.OptionCache{}})
	if NewEngineForContext(otherCacheCtx, "no-restricted-imports", opts) == first {
		t.Fatal("different OptionCaches must not share compiled Engine")
	}

	multiOpts := []any{"fs", "path"}
	multiFirst := NewEngineForContext(ctx, "no-restricted-imports", multiOpts)
	if allocs := testing.AllocsPerRun(100, func() {
		if NewEngineForContext(ctx, "no-restricted-imports", multiOpts) != multiFirst {
			t.Fatal("expected cached multi-option Engine")
		}
	}); allocs != 0 {
		t.Fatalf("warm multi-option Engine lookup allocated %v times, want 0", allocs)
	}

	if reads.ObservedProgram() || reads.ObservedExternalFS() {
		t.Fatalf("NewEngineForContext observed Program=%v ExternalFS=%v, want false/false",
			reads.ObservedProgram(), reads.ObservedExternalFS())
	}
}

func BenchmarkNoRestrictedImportsInit10Patterns(b *testing.B) {
	opts := patternsOption(
		"shared/lib/**",
		"!shared/lib/public",
		"internal/*/",
		"@app/api/*",
		"!@app/api/enums",
		"**/legacy/**",
		"../private/*",
		"*.internal.js",
		"pkg/[!a]*/**",
		"legacy-dir/",
	)

	b.Run("unbound_context", func(b *testing.B) {
		ctx := rule.RuleContext{}
		_ = NoRestrictedImportsRule.Run(ctx, opts)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_ = NoRestrictedImportsRule.Run(ctx, opts)
		}
	})

	b.Run("shared_options", func(b *testing.B) {
		ctx := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: &rule.OptionCache{}})
		_ = NoRestrictedImportsRule.Run(ctx, opts)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_ = NoRestrictedImportsRule.Run(ctx, opts)
		}
	})

	b.Run("multi_option_engine_lookup", func(b *testing.B) {
		multiOpts := []any{"fs", "path", "child_process"}
		ctx := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: &rule.OptionCache{}})
		first := NewEngineForContext(ctx, "no-restricted-imports", multiOpts)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if NewEngineForContext(ctx, "no-restricted-imports", multiOpts) != first {
				b.Fatal("expected cached Engine")
			}
		}
	})
}

func BenchmarkNoRestrictedImportsDeepPathMatch(b *testing.B) {
	engine := NewEngine(patternsOption("d0"))
	parts := make([]string, 64)
	for i := range parts {
		parts[i] = "d" + strconv.Itoa(i)
	}
	source := strings.Join(parts, "/")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if !isRestrictedPattern(source, &engine.patterns[0]) {
			b.Fatal("expected match")
		}
	}
}
