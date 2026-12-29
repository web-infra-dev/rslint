package no_internal_modules

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
)

func TestNoInternalModulesOptionCacheReuse(t *testing.T) {
	compiles, cleanup := import_utils.WithGlobCompileCounterForTest()
	defer cleanup()

	sharedCache := &rule.FileCache{Options: new(rule.OptionCache)}
	ctx := (rule.RuleContext{}).WithFileCache(sharedCache)
	opts := []any{map[string]any{"forbid": []any{"**/internal/*", "plugin{1,2}/**", "app/**/**", "", "#comment"}}}

	before := compiles()
	first := getCompiledOptions(ctx, opts)
	if delta := compiles() - before; delta != 5 {
		t.Fatalf("first getCompiledOptions compiled %d patterns, want 5", delta)
	}
	before = compiles()
	second := getCompiledOptions(ctx, opts)
	if first != second {
		t.Fatal("same OptionCache and options slice should reuse compiledOptions")
	}
	if delta := compiles() - before; delta != 0 {
		t.Fatalf("cached getCompiledOptions compiled %d patterns, want 0", delta)
	}
	if !first.forbid || len(first.patterns) != 5 {
		t.Fatalf("unexpected compiled options: forbid=%v len(patterns)=%d", first.forbid, len(first.patterns))
	}
	for i := range first.patterns {
		if !first.patterns[i].Cached() {
			t.Fatalf("pattern[%d] should stay within cache admission cap", i)
		}
	}

	var globCache import_utils.GlobMatcherCache
	before = compiles()
	if !globCache.TestRe(first.patterns[0], "a/internal/b") || globCache.TestRe(first.patterns[0], "internal/b") {
		t.Fatal("cached pattern[0] failed expected MakeRe matches")
	}
	if !globCache.TestRe(first.patterns[1], "plugin2/file") {
		t.Fatal("cached pattern[1] failed expected MakeRe match")
	}
	if globCache.TestRe(first.patterns[2], "app/a") || !globCache.TestRe(first.patterns[2], "app/a/b") {
		t.Fatal("cached pattern[2] failed expected MakeRe globstar semantics")
	}
	if globCache.TestRe(first.patterns[3], "") || globCache.TestRe(first.patterns[4], "#comment") {
		t.Fatal("cached empty/comment patterns unexpectedly matched")
	}
	if delta := compiles() - before; delta != 0 {
		t.Fatalf("cached patterns compiled %d times on match, want 0", delta)
	}

	otherCtx := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: new(rule.OptionCache)})
	before = compiles()
	other := getCompiledOptions(otherCtx, opts)
	if other == first {
		t.Fatal("different OptionCaches must not share compiledOptions")
	}
	if delta := compiles() - before; delta != 5 {
		t.Fatalf("separate OptionCache compiled %d patterns, want 5", delta)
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

func TestNoInternalModulesOptionCacheBoundsOversizedGlobs(t *testing.T) {
	compiles, cleanup := import_utils.WithGlobCompileCounterForTest()
	defer cleanup()

	sharedCache := &rule.FileCache{Options: new(rule.OptionCache)}
	longPattern := strings.Repeat("a/", 2100) + "*"
	opts := []any{map[string]any{"forbid": []any{"@pkg/{01..80}", longPattern}}}
	ctx := (rule.RuleContext{}).WithFileCache(sharedCache)

	compiled := getCompiledOptions(ctx, opts)
	if len(compiled.patterns) != 2 {
		t.Fatalf("len(patterns) = %d, want 2", len(compiled.patterns))
	}
	if compiled.patterns[0].Cached() {
		t.Fatal("expected @pkg/{01..80} to be rejected from OptionCache matcher retention")
	}
	if compiled.patterns[1].Cached() {
		t.Fatal("expected >4KiB pattern to be rejected from OptionCache matcher retention")
	}

	// Option struct itself is still cached; oversized matchers are reused per file.
	before := compiles()
	if again := getCompiledOptions(ctx, opts); again != compiled {
		t.Fatal("same OptionCache should still reuse compiledOptions wrapper")
	}
	if delta := compiles() - before; delta != 0 {
		t.Fatalf("cached oversized option lookup compiled %d times, want 0", delta)
	}

	// End-to-end per-file reuse across multiple imports in one file.
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/app/index.ts",
		PathKey:  "/app/index.ts",
	}, `import "@pkg/01";
import "@pkg/42";
import "@pkg/81";
`, core.ScriptKindTS)

	runFile := func() []string {
		var reported []string
		fileCtx := (rule.RuleContext{
			SourceFile: sf,
		}).WithReporter(NoInternalModulesRule.Name, rule.SeverityError, func(d rule.RuleDiagnostic) {
			reported = append(reported, d.Message.Description)
		}).WithFileCache(&rule.FileCache{Options: sharedCache.Options})
		listeners := NoInternalModulesRule.Run(fileCtx, opts)
		var visit func(*ast.Node)
		visit = func(node *ast.Node) {
			if listener := listeners[node.Kind]; listener != nil {
				listener(node)
			}
			node.ForEachChild(func(child *ast.Node) bool { visit(child); return false })
		}
		visit(sf.AsNode())
		return reported
	}

	// File 1: each oversized pattern compiles at most once across all 3 imports
	// (2 patterns total: @pkg/{01..80} tested for all 3, longPattern tested after @pkg/{01..80} misses on @pkg/81).
	before = compiles()
	reported1 := runFile()
	if delta := compiles() - before; delta != 2 {
		t.Fatalf("first file compiled oversized globs %d times across 3 imports, want 2", delta)
	}
	if len(reported1) != 2 ||
		reported1[0] != `Reaching to "@pkg/01" is not allowed.` ||
		reported1[1] != `Reaching to "@pkg/42" is not allowed.` {
		t.Fatalf("unexpected diagnostics: %v", reported1)
	}

	// File 2: oversized matchers were not pinned in OptionCache, so a new file
	// compiles them on demand (once per pattern for the file).
	before = compiles()
	reported2 := runFile()
	if delta := compiles() - before; delta != 2 {
		t.Fatalf("second file compiled oversized globs %d times, want 2", delta)
	}
	if len(reported2) != 2 {
		t.Fatalf("unexpected diagnostics on second file: %v", reported2)
	}
}
