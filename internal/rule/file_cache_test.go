package rule

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
)

type fileCacheTestKey struct{}

func TestCachedByFileReusesWithinOneFile(t *testing.T) {
	ctx := RuleContext{}.WithFileCache(NewFileCache())
	created := 0
	build := func() *int {
		created++
		return new(int)
	}

	first := CachedByFile(ctx, fileCacheTestKey{}, build)
	second := CachedByFile(ctx, fileCacheTestKey{}, build)
	if first != second {
		t.Fatal("same file cache did not reuse its value")
	}
	if created != 1 {
		t.Fatalf("builder called %d times, want 1", created)
	}
}

func TestCachedByFileSeparatesFiles(t *testing.T) {
	first := CachedByFile(
		RuleContext{}.WithFileCache(NewFileCache()),
		fileCacheTestKey{},
		func() *int { return new(int) },
	)
	second := CachedByFile(
		RuleContext{}.WithFileCache(NewFileCache()),
		fileCacheTestKey{},
		func() *int { return new(int) },
	)
	if first == second {
		t.Fatal("different file caches reused a value")
	}
}

func TestCachedByFileWithoutCacheBuildsEveryTime(t *testing.T) {
	created := 0
	build := func() *int {
		created++
		return new(int)
	}
	ctx := RuleContext{}
	first := CachedByFile(ctx, fileCacheTestKey{}, build)
	second := CachedByFile(ctx, fileCacheTestKey{}, build)
	if first == second {
		t.Fatal("context without a file cache unexpectedly reused a value")
	}
	if created != 2 {
		t.Fatalf("builder called %d times, want 2", created)
	}
}

func TestRuleContextProcessCurrentDirectoryUsesFileSharedState(t *testing.T) {
	ctx := RuleContext{}.WithFileCache(
		NewFileCacheWithProcessCurrentDirectory("/repo"),
	)
	if got := ctx.ProcessCurrentDirectory(); got != "/repo" {
		t.Fatalf("ProcessCurrentDirectory() = %q, want /repo", got)
	}
	if got := (&RuleContext{}).ProcessCurrentDirectory(); got != "" {
		t.Fatalf("empty ProcessCurrentDirectory() = %q, want empty", got)
	}
}

func TestRuleContextFileScopedPreservesFileStateAndDropsReporter(t *testing.T) {
	sf := &ast.SourceFile{}
	cache := NewFileCacheWithProcessCurrentDirectory("/repo")
	globals := NewGlobals(LanguageOptions{SourceType: "script"}, GlobalsInit{}, map[string]GlobalAccess{"String": GlobalAccessOff}, nil, nil)
	exported := NewExported(map[string]bool{"sharedGlobal": true}, nil)
	comments := &CommentStore{}
	refs := &RefStore{}
	bom := &SourceBOM{}
	prog := &stubProgramBinding{valid: true, owned: sf}
	tc := new(checker.Checker)
	checkerCache := NewCheckerCache(tc)
	ctx := RuleContext{
		SourceFile:          sf,
		Settings:            map[string]any{"k": "v"},
		LanguageOptions:     LanguageOptions{SourceType: "script"},
		Globals:             globals,
		Exported:            exported,
		Comments:            comments,
		Refs:                refs,
		BOM:                 bom,
		program:             prog,
		TypeChecker:         tc,
		DisableManager:      &DisableManager{},
		TypeServicesEnabled: true,
	}.WithFileCache(cache).WithCheckerCache(checkerCache).WithReporter("test-rule", SeverityWarning, func(RuleDiagnostic) {})

	scoped := ctx.FileScoped()
	if scoped.SourceFile != sf {
		t.Fatal("FileScoped dropped SourceFile")
	}
	if scoped.LanguageOptions.EffectiveSourceType() != "script" {
		t.Fatalf("FileScoped LanguageOptions = %q, want script", scoped.LanguageOptions.EffectiveSourceType())
	}
	if scoped.fileCache != cache {
		t.Fatal("FileScoped dropped FileCache")
	}
	if scoped.Globals.Access("String").IsDeclared() {
		t.Fatal("FileScoped dropped Globals")
	}
	if !scoped.Exported.Has("sharedGlobal") {
		t.Fatal("FileScoped dropped Exported")
	}
	if scoped.Comments != comments {
		t.Fatal("FileScoped dropped Comments")
	}
	if scoped.Refs != refs {
		t.Fatal("FileScoped dropped Refs")
	}
	if scoped.BOM != bom {
		t.Fatal("FileScoped dropped BOM")
	}
	if scoped.program != prog {
		t.Fatal("FileScoped dropped program")
	}
	if scoped.TypeChecker != tc {
		t.Fatal("FileScoped dropped TypeChecker")
	}
	if scoped.CheckerCache() != ctx.CheckerCache() || scoped.CheckerCache() != checkerCache {
		t.Fatal("FileScoped dropped CheckerCache")
	}
	if !scoped.TypeServicesEnabled {
		t.Fatal("FileScoped dropped TypeServicesEnabled")
	}
	if scoped.Settings != nil {
		t.Fatal("FileScoped retained Settings")
	}
	if scoped.DisableManager != nil {
		t.Fatal("FileScoped retained DisableManager")
	}
	if scoped.reporter.consumer.Report != nil || scoped.reporter.ruleName != "" {
		t.Fatal("FileScoped retained reporter state")
	}
}

func TestFileCacheSourceIndexAndJSXHelpers(t *testing.T) {
	t.Parallel()

	// Nil receiver safety.
	var nilCache *FileCache
	if nilCache.SourceIndex() != nil {
		t.Fatal("nil FileCache.SourceIndex() must be nil")
	}
	nilCache.SetSourceIndex("ignored")
	if got := nilCache.BumpSourceIndexProbes(3); got != 0 {
		t.Fatalf("nil FileCache.BumpSourceIndexProbes(3) = %d, want 0", got)
	}
	if _, ok := nilCache.JSXMayHave(); ok {
		t.Fatal("nil FileCache.JSXMayHave() must report ok=false")
	}
	nilCache.SetJSXMayHave(true)

	cache := NewFileCache()
	ctx := RuleContext{}.WithFileCache(cache)
	if ctx.FileCache() != cache {
		t.Fatal("RuleContext.FileCache() did not return attached FileCache")
	}
	if (RuleContext{}).FileCache() != nil {
		t.Fatal("zero RuleContext.FileCache() must be nil")
	}

	// Direct source index storage must not allocate the generic values map.
	if cache.SourceIndex() != nil {
		t.Fatal("fresh FileCache.SourceIndex() must be nil")
	}
	sentinel := new(int)
	cache.SetSourceIndex(sentinel)
	if cache.SourceIndex() != sentinel {
		t.Fatal("FileCache.SourceIndex() did not return stored value")
	}
	if cache.values != nil {
		t.Fatal("SetSourceIndex unexpectedly allocated FileCache.values map")
	}

	// Probe counter accumulation, non-positive no-op, and saturation.
	if got := cache.BumpSourceIndexProbes(0); got != 0 {
		t.Fatalf("BumpSourceIndexProbes(0) = %d, want 0", got)
	}
	if got := cache.BumpSourceIndexProbes(-5); got != 0 {
		t.Fatalf("BumpSourceIndexProbes(-5) = %d, want 0", got)
	}
	if got := cache.BumpSourceIndexProbes(3); got != 3 {
		t.Fatalf("BumpSourceIndexProbes(3) = %d, want 3", got)
	}
	if got := cache.BumpSourceIndexProbes(6); got != 9 {
		t.Fatalf("BumpSourceIndexProbes(6) = %d, want 9", got)
	}
	if got := cache.BumpSourceIndexProbes(1 << 20); got != ^uint16(0) {
		t.Fatalf("BumpSourceIndexProbes(overflow) = %d, want %d", got, ^uint16(0))
	}
	if got := cache.BumpSourceIndexProbes(1); got != ^uint16(0) {
		t.Fatalf("BumpSourceIndexProbes(post-saturation) = %d, want %d", got, ^uint16(0))
	}

	// Memoized JSX flag.
	if _, ok := cache.JSXMayHave(); ok {
		t.Fatal("fresh FileCache.JSXMayHave() must report ok=false")
	}
	cache.SetJSXMayHave(false)
	if got, ok := cache.JSXMayHave(); !ok || got {
		t.Fatalf("JSXMayHave() = (%v, %v), want (false, true)", got, ok)
	}
	cache.SetJSXMayHave(true)
	if got, ok := cache.JSXMayHave(); !ok || !got {
		t.Fatalf("JSXMayHave() = (%v, %v), want (true, true)", got, ok)
	}
	if cache.values != nil {
		t.Fatal("JSXMayHave/BumpSourceIndexProbes unexpectedly allocated FileCache.values map")
	}
}
