package rule

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	rslint_utils "github.com/web-infra-dev/rslint/internal/utils"
)

func TestCachedByEnvironmentSharesFilesAndSeparatesInputs(t *testing.T) {
	p := lintprogram.NewFromCompiler(programCacheTestProgram(t))
	environment := &RuleEnvironment{}
	context := func(environment *RuleEnvironment) RuleContext {
		return (RuleContext{}).WithProgram(p).WithFileCache(NewFileCacheWithEnvironment("/repo", environment))
	}
	var builds atomic.Int32
	build := func() *int {
		builds.Add(1)
		return new(int)
	}
	var workers sync.WaitGroup
	results := make([]*int, 8)
	for i := range results {
		workers.Go(func() {
			results[i] = CachedByEnvironment(context(environment), programCacheTestKey{}, build)
		})
	}
	workers.Wait()
	for _, result := range results {
		if result != results[0] {
			t.Fatal("files sharing an environment received different values")
		}
	}
	if builds.Load() != 1 {
		t.Fatalf("concurrent initialization ran %d times, want 1", builds.Load())
	}
	if CachedByEnvironment(context(&RuleEnvironment{}), programCacheTestKey{}, build) == results[0] {
		t.Fatal("different environments reused a value")
	}
	if CachedByEnvironment(context(environment), "other input", build) == results[0] {
		t.Fatal("different construction inputs reused a value")
	}
	other := (RuleContext{}).WithProgram(lintprogram.NewFromCompiler(programCacheTestProgram(t))).
		WithFileCache(NewFileCacheWithEnvironment("/repo", environment))
	if CachedByEnvironment(other, programCacheTestKey{}, build) == results[0] {
		t.Fatal("different Program generations reused a value")
	}
}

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

func TestCachedByOptionsDoesNotObserveProgram(t *testing.T) {
	p := lintprogram.NewFromCompiler(programCacheTestProgram(t))
	var cache OptionCache
	context := func(p *lintprogram.Program) RuleContext {
		return (RuleContext{}).WithProgram(p).WithFileCache(&FileCache{Options: &cache})
	}
	preloaded, fresh := []any{"local"}, []any{"local"}
	var builds atomic.Int32
	build := func() int32 { return builds.Add(1) }
	CachedByOptions(context(p), preloaded, build)
	var workers sync.WaitGroup
	for _, options := range [][]any{fresh, fresh, preloaded} {
		workers.Go(func() {
			var reads lintprogram.ExternalReadTracker
			ctx := context(p.WithExternalReadTracker(&reads))
			CachedByOptions(ctx, options, build)
			if reads.ObservedProgram() || reads.ObservedExternalFS() {
				t.Error("parsing or reusing options introduced a source dependency")
			}
		})
	}
	workers.Wait()
	if builds.Load() != 2 {
		t.Fatalf("parsed options %d times, want 2", builds.Load())
	}
}

func TestCachedByEnvironmentWithoutIdentityBuildsEveryTime(t *testing.T) {
	for _, ctx := range []RuleContext{{}, (RuleContext{}).WithFileCache(NewFileCache())} {
		builds := 0
		build := func() int { builds++; return builds }
		first := CachedByEnvironment(ctx, programCacheTestKey{}, build)
		second := CachedByEnvironment(ctx, programCacheTestKey{}, build)
		if first != 1 || second != 2 {
			t.Fatal("unbound context cached mutable configuration")
		}
	}
}

type programCacheTestKey struct{}

func TestRuleContextBindsOneProgramGeneration(t *testing.T) {
	raw := programCacheTestProgram(t)
	sourceFile := raw.GetSourceFile("/program-cache-fixture/file.ts")
	if sourceFile == nil {
		t.Fatal("fixture source file was not parsed")
	}
	if !sourceFile.IsBound() {
		binder.BindSourceFile(sourceFile)
	}
	sourceOnly, err := lintprogram.NewFromBoundSources(raw, []*ast.SourceFile{sourceFile})
	if err != nil {
		t.Fatalf("NewFromBoundSources: %v", err)
	}

	var reads lintprogram.ExternalReadTracker
	compilerBacked := lintprogram.NewFromCompiler(raw).WithExternalReadTracker(&reads)
	ctx := (RuleContext{SourceFile: sourceFile}).WithProgram(compilerBacked)
	if reads.ObservedProgram() {
		t.Fatal("binding a context counted as a rule read")
	}
	if ctx.Program() != compilerBacked || !reads.ObservedProgram() || reads.ObservedExternalFS() {
		t.Fatal("obtaining the Program must register its source universe as a dependency")
	}
	if sourceOnly.CanProvideTypeChecker(sourceFile) {
		t.Fatal("source-only Program unexpectedly provided a checker")
	}

	defer func() {
		if recover() == nil {
			t.Fatal("rebinding a context to another Program did not panic")
		}
	}()
	_ = ctx.WithProgram(sourceOnly)
}

func TestRuleContextRejectsForeignSourceGeneration(t *testing.T) {
	owner := lintprogram.NewFromCompiler(programCacheTestProgram(t))
	foreignRaw := programCacheTestProgram(t)
	foreign := foreignRaw.GetSourceFile("/program-cache-fixture/file.ts")
	if foreign == nil {
		t.Fatal("foreign fixture source file was not parsed")
	}

	defer func() {
		if recover() == nil {
			t.Fatal("binding a foreign AST generation did not panic")
		}
	}()
	_ = (RuleContext{SourceFile: foreign}).WithProgram(owner)
}

func TestCachedByProgramSharesCompilerGenerationAcrossFacades(t *testing.T) {
	raw := programCacheTestProgram(t)
	firstContext := (RuleContext{}).WithProgram(lintprogram.NewFromCompiler(raw))
	secondContext := (RuleContext{}).WithProgram(lintprogram.NewFromCompiler(raw))

	builds := 0
	build := func() *int {
		builds++
		value := builds
		return &value
	}
	first := CachedByProgram(firstContext, programCacheTestKey{}, build)
	second := CachedByProgram(secondContext, programCacheTestKey{}, build)
	if builds != 1 || first != second {
		t.Fatalf("shared generation cache: builds=%d same=%v", builds, first == second)
	}
}

func programCacheTestProgram(t *testing.T) *compiler.Program {
	t.Helper()
	files := map[string]string{
		"/program-cache-fixture/file.ts":       `import "./dependency"; export const value = 1;`,
		"/program-cache-fixture/dependency.ts": "export const dependency = 1;\n",
	}
	fs := rslint_utils.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := rslint_utils.CreateCompilerHost("/", fs)
	raw, err := rslint_utils.CreateProgramFromOptions(true, &core.CompilerOptions{}, []string{"/program-cache-fixture/file.ts"}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}
	return raw
}
