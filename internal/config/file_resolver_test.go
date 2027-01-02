package config

import (
	"fmt"
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/config/gitignore"
)

func TestFileConfigResolverClearTargetCachesAndBound(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	entries := RslintConfig{
		{Ignores: []string{"ignored/**"}},
		{Rules: Rules{"no-console": "error"}},
	}

	t.Run("ClearTargetCaches clears filePlans and directoryBlocks while retaining shapePlans", func(t *testing.T) {
		pathSpaces := NewPathSpaceSnapshot(map[string]RslintConfig{root: entries}, osvfs.FS())
		resolver, err := NewFileConfigResolverWithPathSpaces(entries, root, osvfs.FS(), pathSpaces, baseRuleCatalog(), nil)
		if err != nil {
			t.Fatal(err)
		}

		// Calling ClearTargetCaches before lazy targetResolver init must not panic
		// or eagerly compile targetResolver.
		resolver.ClearTargetCaches()
		if resolver.targetResolverReady.Load() {
			t.Fatal("ClearTargetCaches eagerly initialized lazy targetResolver")
		}

		fileA := tspath.ResolvePath(root, "src/a.ts")
		fileIgnored := tspath.ResolvePath(root, "ignored/sub/b.ts")
		first := resolver.ResolveTarget(PathIdentity{Path: fileA, CanonicalPath: fileA, CanonicalParentPath: tspath.GetDirectoryPath(fileA)})
		if first.MergedConfig == nil || first.GloballyIgnored {
			t.Fatalf("unexpected resolution for %q: %+v", fileA, first)
		}
		ignored := resolver.ResolveTarget(PathIdentity{Path: fileIgnored, CanonicalPath: fileIgnored, CanonicalParentPath: tspath.GetDirectoryPath(fileIgnored)})
		if !ignored.GloballyIgnored {
			t.Fatalf("expected %q to be globally ignored", fileIgnored)
		}

		if resolver.filePlans.entries.Size() != 2 {
			t.Fatalf("filePlans size = %d, want 2", resolver.filePlans.entries.Size())
		}
		if resolver.targetResolver.directoryBlocks.entries.Size() == 0 {
			t.Fatal("expected directoryBlocks to be populated")
		}
		shapesBefore := resolver.shapePlans.entries.Size()
		if shapesBefore != 1 {
			t.Fatalf("shapePlans size = %d, want 1", shapesBefore)
		}

		resolver.ClearTargetCaches()
		if got := resolver.filePlans.entries.Size(); got != 0 {
			t.Fatalf("filePlans size after ClearTargetCaches = %d, want 0", got)
		}
		if got := resolver.targetResolver.directoryBlocks.entries.Size(); got != 0 {
			t.Fatalf("directoryBlocks size after ClearTargetCaches = %d, want 0", got)
		}
		if got := resolver.shapePlans.entries.Size(); got != shapesBefore {
			t.Fatalf("shapePlans size after ClearTargetCaches = %d, want %d", got, shapesBefore)
		}

		// Re-resolving reuses the retained shapePlan (same *MergedConfig pointer).
		second := resolver.ResolveTarget(PathIdentity{Path: fileA, CanonicalPath: fileA, CanonicalParentPath: tspath.GetDirectoryPath(fileA)})
		if second.MergedConfig != first.MergedConfig {
			t.Fatal("ClearTargetCaches discarded retained shapePlan MergedConfig")
		}
	})

	t.Run("SetTargetCacheLimit bounds filePlans and directoryBlocks under concurrent access", func(t *testing.T) {
		const limit = 16
		resolver := NewFileConfigResolverWithFS(entries, root, osvfs.FS(), baseRuleCatalog())
		resolver.SetTargetCacheLimit(limit)

		for i := range limit * 4 {
			file := tspath.ResolvePath(root, fmt.Sprintf("dir-%d/file-%d.ts", i, i))
			res := resolver.ResolveTarget(PathIdentity{
				Path:                file,
				CanonicalPath:       file,
				CanonicalParentPath: tspath.GetDirectoryPath(file),
			})
			if res.MergedConfig == nil || res.GloballyIgnored {
				t.Fatalf("file %q resolution = %+v, want active config", file, res)
			}
		}
		if got := resolver.filePlans.entries.Size(); got > limit {
			t.Fatalf("filePlans size = %d, exceeds bound %d", got, limit)
		}
		if got := resolver.targetResolver.directoryBlocks.entries.Size(); got > limit*2 {
			t.Fatalf("directoryBlocks size = %d, exceeds bound %d", got, limit*2)
		}
		if got := resolver.shapePlans.entries.Size(); got != 1 {
			t.Fatalf("shapePlans size = %d, want 1", got)
		}

		// Concurrent stress with -race: ResolveTarget + ClearTargetCaches.
		var wg sync.WaitGroup
		for worker := range 8 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := range 64 {
					file := tspath.ResolvePath(root, fmt.Sprintf("w%d/d%d/f.ts", id, i))
					res := resolver.ResolveTarget(PathIdentity{
						Path:                file,
						CanonicalPath:       file,
						CanonicalParentPath: tspath.GetDirectoryPath(file),
					})
					if res.MergedConfig == nil {
						t.Errorf("concurrent ResolveTarget(%q) returned nil MergedConfig", file)
						return
					}
					if i%17 == 0 {
						resolver.ClearTargetCaches()
					}
				}
			}(worker)
		}
		wg.Wait()
	})

	t.Run("ClearTargetCaches clears matchSources and GitPolicy dirPlans and SetTargetCacheLimit enforces cap immediately", func(t *testing.T) {
		cursor := gitignore.NewCursor(root, true)
		_, patterns := cursor.AppendSourcePatterns(root, "*.tmp\n")
		gitPolicy := NewGitPolicy(gitignore.Snapshot{
			UseCaseSensitive: true,
			Roots:            []string{root},
			Sources: []gitignore.Source{{
				Directory: root,
				Patterns:  patterns,
			}},
		})
		pathSpaces := NewPathSpaceSnapshot(map[string]RslintConfig{root: entries}, osvfs.FS())
		resolver, err := NewFileConfigResolverWithPathSpaces(entries, root, osvfs.FS(), pathSpaces, baseRuleCatalog(), gitPolicy)
		if err != nil {
			t.Fatal(err)
		}

		// Populate filePlans, directoryBlocks, matchSources, and gitPolicy.dirPlans before setting a limit.
		for i := range 4 {
			file := tspath.ResolvePath(root, fmt.Sprintf("sub-%d/file.ts", i))
			_ = resolver.ResolveTarget(PathIdentity{
				Path:                file,
				CanonicalPath:       file,
				CanonicalParentPath: tspath.GetDirectoryPath(file),
			})
		}
		resolver.matchSources.getOrInit(resolver.matchSource, func() bool { return true })
		countDirPlans := func() int {
			n := 0
			gitPolicy.dirPlans.Range(func(_, _ any) bool {
				n++
				return true
			})
			return n
		}
		if countDirPlans() == 0 {
			t.Fatal("expected GitPolicy.dirPlans to be populated")
		}
		if resolver.matchSources.entries.Size() == 0 {
			t.Fatal("expected matchSources to be populated")
		}

		// Setting a cap at or below current filePlanCount must immediately clear all target caches.
		resolver.SetTargetCacheLimit(4)
		if got := resolver.filePlans.entries.Size(); got != 0 {
			t.Fatalf("filePlans size after SetTargetCacheLimit(4) = %d, want 0", got)
		}
		if got := resolver.matchSources.entries.Size(); got != 0 {
			t.Fatalf("matchSources size after SetTargetCacheLimit(4) = %d, want 0", got)
		}
		if got := countDirPlans(); got != 0 {
			t.Fatalf("GitPolicy.dirPlans count after SetTargetCacheLimit(4) = %d, want 0", got)
		}
	})

	t.Run("delayed threshold CAS check never wipes newer count and concurrent misses never undercount", func(t *testing.T) {
		const limit = 8
		resolver := NewFileConfigResolverWithFS(entries, root, osvfs.FS(), baseRuleCatalog())
		resolver.SetTargetCacheLimit(limit)

		// Populate fewer entries than limit (simulating newer inserts after
		// another goroutine already reset the cache) and invoke the CAS limit
		// check directly: it must leave both filePlanCount and filePlans intact.
		for i := range 3 {
			file := tspath.ResolvePath(root, fmt.Sprintf("cas-fresh-%d.ts", i))
			_ = resolver.ResolveTarget(PathIdentity{
				Path:                file,
				CanonicalPath:       file,
				CanonicalParentPath: tspath.GetDirectoryPath(file),
			})
		}
		resolver.maybeClearTargetCachesForLimit(limit)
		if got := resolver.filePlanCount.Load(); got != 3 {
			t.Fatalf("delayed maybeClearTargetCachesForLimit wiped filePlanCount = %d, want 3", got)
		}
		if got := resolver.filePlans.entries.Size(); got != 3 {
			t.Fatalf("delayed maybeClearTargetCachesForLimit cleared filePlans size = %d, want 3", got)
		}

		// Once filePlanCount reaches limit, the CAS check clears caches and
		// resets count to 0; a subsequent insert must be counted as 1.
		for i := 3; i < limit; i++ {
			file := tspath.ResolvePath(root, fmt.Sprintf("cas-fresh-%d.ts", i))
			_ = resolver.ResolveTarget(PathIdentity{
				Path:                file,
				CanonicalPath:       file,
				CanonicalParentPath: tspath.GetDirectoryPath(file),
			})
		}
		resolver.maybeClearTargetCachesForLimit(limit)
		if got := resolver.filePlanCount.Load(); got != 0 {
			t.Fatalf("filePlanCount after hitting limit = %d, want 0", got)
		}
		if got := resolver.filePlans.entries.Size(); got != 0 {
			t.Fatalf("filePlans size after hitting limit = %d, want 0", got)
		}
		postClear := tspath.ResolvePath(root, "cas-post-clear.ts")
		_ = resolver.ResolveTarget(PathIdentity{
			Path:                postClear,
			CanonicalPath:       postClear,
			CanonicalParentPath: tspath.GetDirectoryPath(postClear),
		})
		if got := resolver.filePlanCount.Load(); got != 1 {
			t.Fatalf("filePlanCount after post-clear insert = %d, want 1", got)
		}

		// Concurrent misses interleaved with SetTargetCacheLimit and
		// ClearTargetCaches must never undercount retained filePlans entries.
		for round := range 8 {
			var wg sync.WaitGroup
			for worker := range 8 {
				wg.Add(1)
				go func(id int) {
					defer wg.Done()
					for i := range 32 {
						file := tspath.ResolvePath(root, fmt.Sprintf("r%d/w%d/f%d.ts", round, id, i))
						res := resolver.ResolveTarget(PathIdentity{
							Path:                file,
							CanonicalPath:       file,
							CanonicalParentPath: tspath.GetDirectoryPath(file),
						})
						if res.MergedConfig == nil {
							t.Errorf("concurrent ResolveTarget(%q) returned nil MergedConfig", file)
							return
						}
					}
				}(worker)
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range 32 {
					if i%2 == 0 {
						resolver.SetTargetCacheLimit(limit)
					} else {
						resolver.ClearTargetCaches()
					}
				}
			}()
			wg.Wait()

			entriesSize := int64(resolver.filePlans.entries.Size())
			planCount := resolver.filePlanCount.Load()
			if entriesSize > planCount {
				t.Fatalf("round %d: undercounted filePlans: entries=%d > filePlanCount=%d", round, entriesSize, planCount)
			}
		}
	})

	t.Run("dirSharesCachedParentBase normalizes Windows drive-letter casing", func(t *testing.T) {
		base := configTargetBase{
			directory:         "c:/repo",
			physicalDirectory: "c:/repo",
		}
		if !dirSharesCachedParentBase("C:/repo/a/b", "C:/repo/a", base) {
			t.Fatal("expected C:/repo/a/b and C:/repo/a to share cached parent base c:/repo")
		}
		if dirSharesCachedParentBase("C:/repo/a", "C:/repo", base) {
			t.Fatal("base directory itself is not a strict descendant")
		}
		if dirSharesCachedParentBase("C:/repo/a/b", "c:/repo/a", configTargetBase{
			directory:         "c:/repo",
			physicalDirectory: "d:/real",
		}) != true {
			t.Fatal("expected mixed drive-case dir/parent under base.directory to match")
		}
		if !dirSharesCachedParentBase("D:/real/a/b", "d:/real/a", configTargetBase{
			directory:         "c:/repo",
			physicalDirectory: "d:/real",
		}) {
			t.Fatal("expected mixed drive-case dir/parent under base.physicalDirectory to match")
		}
	})
}
