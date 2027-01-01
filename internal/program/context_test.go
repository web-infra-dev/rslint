package program_test

import (
	"context"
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
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

type programCacheTestKey struct{}

func TestCachedByEnvironmentSharesFilesAndSeparatesInputs(t *testing.T) {
	p := lintprogram.NewFromCompiler(programCacheTestProgram(t))
	environment := &rule.RuleEnvironment{}
	context := func(environment *rule.RuleEnvironment) rule.RuleContext {
		return lintprogram.BindContext(rule.RuleContext{}, p).
			WithFileCache(rule.NewFileCacheWithEnvironment("/repo", environment))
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
			results[i] = lintprogram.CachedByEnvironment(context(environment), programCacheTestKey{}, build)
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
	if lintprogram.CachedByEnvironment(context(&rule.RuleEnvironment{}), programCacheTestKey{}, build) == results[0] {
		t.Fatal("different environments reused a value")
	}
	if lintprogram.CachedByEnvironment(context(environment), "other input", build) == results[0] {
		t.Fatal("different construction inputs reused a value")
	}
	other := lintprogram.BindContext(rule.RuleContext{}, lintprogram.NewFromCompiler(programCacheTestProgram(t))).
		WithFileCache(rule.NewFileCacheWithEnvironment("/repo", environment))
	if lintprogram.CachedByEnvironment(other, programCacheTestKey{}, build) == results[0] {
		t.Fatal("different Program generations reused a value")
	}
}

func TestCachedByOptionsDoesNotObserveProgram(t *testing.T) {
	p := lintprogram.NewFromCompiler(programCacheTestProgram(t))
	var cache rule.OptionCache
	context := func(p *lintprogram.Program) rule.RuleContext {
		return lintprogram.BindContext(rule.RuleContext{}, p).
			WithFileCache(&rule.FileCache{Options: &cache})
	}
	preloaded, fresh := []any{"local"}, []any{"local"}
	var builds atomic.Int32
	build := func() int32 { return builds.Add(1) }
	rule.CachedByOptions(context(p), preloaded, build)
	var workers sync.WaitGroup
	for _, options := range [][]any{fresh, fresh, preloaded} {
		workers.Go(func() {
			var reads lintprogram.ExternalReadTracker
			ctx := context(p.WithExternalReadTracker(&reads))
			rule.CachedByOptions(ctx, options, build)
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
	for _, ctx := range []rule.RuleContext{{}, (rule.RuleContext{}).WithFileCache(rule.NewFileCache())} {
		builds := 0
		build := func() int { builds++; return builds }
		first := lintprogram.CachedByEnvironment(ctx, programCacheTestKey{}, build)
		second := lintprogram.CachedByEnvironment(ctx, programCacheTestKey{}, build)
		if first != 1 || second != 2 {
			t.Fatal("unbound context cached mutable configuration")
		}
	}
}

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
	ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: sourceFile}, compilerBacked)
	if reads.ObservedProgram() {
		t.Fatal("binding a context counted as a rule read")
	}
	if lintprogram.FromContext(&ctx) != compilerBacked || !reads.ObservedProgram() || reads.ObservedExternalFS() {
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
	_ = lintprogram.BindContext(ctx, sourceOnly)
}

func TestBindContextNilIsUntypedNil(t *testing.T) {
	ctx := lintprogram.BindContext(rule.RuleContext{}, nil)
	if ctx.ProgramBinding() != nil {
		t.Fatal("BindContext with nil *Program stored a typed-nil ProgramBinding")
	}
	if lintprogram.FromContext(&ctx) != nil {
		t.Fatal("FromContext on nil-bound context must return nil")
	}
	if lintprogram.FromContext(nil) != nil {
		t.Fatal("FromContext(nil) must return nil")
	}
	// A subsequent bind onto a nil-bound context must succeed.
	p := lintprogram.NewFromCompiler(programCacheTestProgram(t))
	bound := lintprogram.BindContext(ctx, p)
	if lintprogram.FromContext(&bound) != p {
		t.Fatal("binding after nil BindContext failed")
	}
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
	_ = lintprogram.BindContext(rule.RuleContext{SourceFile: foreign}, owner)
}

func TestCachedByProgramSharesCompilerGenerationAcrossFacades(t *testing.T) {
	raw := programCacheTestProgram(t)
	firstContext := lintprogram.BindContext(rule.RuleContext{}, lintprogram.NewFromCompiler(raw))
	secondContext := lintprogram.BindContext(rule.RuleContext{}, lintprogram.NewFromCompiler(raw))

	builds := 0
	build := func() *int {
		builds++
		value := builds
		return &value
	}
	first := lintprogram.CachedByProgram(firstContext, programCacheTestKey{}, build)
	second := lintprogram.CachedByProgram(secondContext, programCacheTestKey{}, build)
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
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost("/", fs)
	raw, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{}, []string{"/program-cache-fixture/file.ts"}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}
	return raw
}

func TestProgramNilContextDiagnosticsNormalization(t *testing.T) {
	files := map[string]string{
		"/nil-ctx/index.ts": `export const value: number = "bad";`,
	}
	for _, isolatedDecl := range []bool{false, true} {
		name := "default"
		if isolatedDecl {
			name = "isolatedDeclarations"
		}
		t.Run(name, func(t *testing.T) {
			opts := &core.CompilerOptions{
				SkipLibCheck: core.TSTrue,
				Declaration:  core.TSTrue,
			}
			if isolatedDecl {
				opts.IsolatedDeclarations = core.TSTrue
			}
			fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
			host := hostfs.CreateCompilerHost("/nil-ctx", fs)
			raw, err := hostfs.CreateProgramFromOptions(true, opts, []string{"/nil-ctx/index.ts"}, host)
			if err != nil {
				t.Fatalf("CreateProgramFromOptions: %v", err)
			}
			prog := lintprogram.NewFromCompiler(raw)
			sf := prog.GetSourceFile("/nil-ctx/index.ts")
			if sf == nil {
				t.Fatal("source file not found")
			}

			//nolint:staticcheck // Deliberately testing nil context normalization.
			noEmit := prog.NoEmitDiagnostics(nil)
			if len(noEmit) == 0 {
				t.Fatal("NoEmitDiagnostics(nil) returned 0 diagnostics, want type error")
			}

			queries := prog.CompilerQueries()
			for _, kind := range []lintprogram.DiagnosticKind{
				lintprogram.ConfigFileParsingDiagnostics,
				lintprogram.OptionsDiagnostics,
				lintprogram.GlobalDiagnostics,
				lintprogram.SyntacticDiagnostics,
				lintprogram.SemanticDiagnostics,
				lintprogram.DeclarationDiagnostics,
			} {
				//nolint:staticcheck // Deliberately testing nil context normalization.
				_ = queries.Diagnostics(nil, kind, nil)
				//nolint:staticcheck // Deliberately testing nil context normalization.
				_ = queries.Diagnostics(nil, kind, sf)
			}
			// Also confirm SemanticDiagnostics(nil, ...) returns the expected error.
			//nolint:staticcheck // Deliberately testing nil context normalization.
			if diags := queries.Diagnostics(nil, lintprogram.SemanticDiagnostics, nil); len(diags) == 0 {
				t.Fatal("CompilerQueries().Diagnostics(nil, SemanticDiagnostics, nil) returned 0 diagnostics")
			}
			// Canceled context still short-circuits cleanly.
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if diags := prog.NoEmitDiagnostics(ctx); len(diags) != 0 {
				t.Fatalf("NoEmitDiagnostics(canceled) returned %d diagnostics, want 0", len(diags))
			}
		})
	}
}
