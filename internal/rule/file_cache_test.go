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

func TestFileCachePreFilterSlot(t *testing.T) {
	t.Parallel()

	// Nil receiver safety.
	var nilCache *FileCache
	if nilCache.PreFilterSlot() != nil {
		t.Fatal("nil FileCache.PreFilterSlot() must be nil")
	}

	cache := NewFileCache()
	ctx := RuleContext{}.WithFileCache(cache)
	if ctx.FileCache() != cache {
		t.Fatal("RuleContext.FileCache() did not return attached FileCache")
	}
	if (RuleContext{}).FileCache() != nil {
		t.Fatal("zero RuleContext.FileCache() must be nil")
	}

	// Direct pre-filter storage must not allocate the generic values map.
	slot := cache.PreFilterSlot()
	if slot == nil {
		t.Fatal("non-nil FileCache.PreFilterSlot() returned nil")
	}
	if slot.Value != nil || slot.State != 0 {
		t.Fatalf("fresh PreFilterSlot = %+v, want zero value", *slot)
	}
	sentinel := new(int)
	slot.Value = sentinel
	slot.State = 0x0002_0009
	if got := cache.PreFilterSlot(); got != slot || got.Value != sentinel || got.State != 0x0002_0009 {
		t.Fatalf("FileCache.PreFilterSlot() did not retain stored slot state: %+v", got)
	}
	if cache.values != nil {
		t.Fatal("PreFilterSlot unexpectedly allocated FileCache.values map")
	}
}

func BenchmarkFileCachePreFilterSlotVsMap(b *testing.B) {
	type mapSlotState struct {
		value any
		state uint32
	}
	sentinel := new(int)

	b.Run("PreFilterSlot_Cold", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var cache FileCache
			slot := cache.PreFilterSlot()
			slot.State++
			if slot.Value != nil {
				b.Fatal("unexpected value")
			}
		}
	})

	b.Run("CachedByFile_Cold", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var cache FileCache
			ctx := (RuleContext{}).WithFileCache(&cache)
			s := CachedByFile(ctx, fileCacheTestKey{}, func() *mapSlotState {
				return &mapSlotState{}
			})
			s.state++
			if s.value != nil {
				b.Fatal("unexpected value")
			}
		}
	})

	b.Run("PreFilterSlot_Warm", func(b *testing.B) {
		cache := NewFileCache()
		cache.PreFilterSlot().Value = sentinel
		b.ReportAllocs()
		for b.Loop() {
			if cache.PreFilterSlot().Value != sentinel {
				b.Fatal("mismatch")
			}
		}
	})

	b.Run("CachedByFile_Warm", func(b *testing.B) {
		cache := NewFileCache()
		ctx := (RuleContext{}).WithFileCache(cache)
		_ = CachedByFile(ctx, fileCacheTestKey{}, func() *int { return sentinel })
		b.ReportAllocs()
		for b.Loop() {
			if CachedByFile(ctx, fileCacheTestKey{}, func() *int { return nil }) != sentinel {
				b.Fatal("mismatch")
			}
		}
	})
}
