package ruleruntime

import (
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
)

type fileRuntimeConcurrentCacheKey struct{}

func TestNewFileRuntimeConcurrentWithEnvironmentCacheInit(t *testing.T) {
	t.Parallel()

	sf := parser.ParseSourceFile(
		ast.SourceFileParseOptions{FileName: "/concurrent.ts", PathKey: "/concurrent.ts"},
		"export const value = 1;\n",
		core.ScriptKindTS,
	)

	// Exercise multiple fresh RuleEnvironments without prior InitCache() so
	// NewFileRuntime and rule.CachedByEnvironment reliably race on the first
	// atomic cache initialization under -race.
	for range 32 {
		env := &rule.RuleEnvironment{
			Settings:        map[string]any{"k": "v"},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Globals:         map[string]rule.GlobalAccess{"customGlobal": rule.GlobalAccessReadonly},
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				<-start
				rt, langOpts, globals, _ := NewFileRuntime(sf, nil, nil, nil, "/", env, nil)
				if langOpts.EffectiveSourceType() != "module" {
					t.Errorf("EffectiveSourceType() = %q, want module", langOpts.EffectiveSourceType())
				}
				if !globals.Access("customGlobal").IsDeclared() {
					t.Error("expected customGlobal to be declared")
				}
				ctx := rule.RuleContext{SourceFile: sf}.WithFileCache(rt.FileCache())
				got := rule.CachedByEnvironment(ctx, fileRuntimeConcurrentCacheKey{}, func() int {
					return 42
				})
				if got != 42 {
					t.Errorf("CachedByEnvironment = %d, want 42", got)
				}
			})
			wg.Go(func() {
				<-start
				ctx := rule.RuleContext{SourceFile: sf}.WithFileCache(rule.NewFileCacheWithEnvironment("/", env))
				got := rule.CachedByEnvironment(ctx, fileRuntimeConcurrentCacheKey{}, func() int {
					return 42
				})
				if got != 42 {
					t.Errorf("CachedByEnvironment = %d, want 42", got)
				}
			})
		}
		close(start)
		wg.Wait()
	}
}
