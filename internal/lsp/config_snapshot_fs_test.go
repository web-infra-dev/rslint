package lsp

import (
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

type caseInsensitiveConfigSnapshotFS struct {
	mockFS
	realpathCalls int
}

func (fsys *caseInsensitiveConfigSnapshotFS) CaseSensitivity() tspath.CaseSensitivity {
	return tspath.CaseInsensitive
}

func (fsys *caseInsensitiveConfigSnapshotFS) Realpath(filePath tspath.RootedPath) tspath.RootedPath {
	fsys.realpathCalls++
	return tspath.RootedPath(fmt.Sprintf("%s#%d", filePath, fsys.realpathCalls))
}

func TestConfigSnapshotFSCaseInsensitiveRealpathIdentity(t *testing.T) {
	underlying := &caseInsensitiveConfigSnapshotFS{}
	fsys := newConfigSnapshotFS(underlying)

	first := fsys.Realpath("/Project/Config")
	second := fsys.Realpath("/project/config")
	if first != second {
		t.Fatalf("alternate casing observed two snapshots: first %q, second %q", first, second)
	}
	if underlying.realpathCalls != 1 {
		t.Fatalf("Realpath calls = %d, want one case-insensitive observation", underlying.realpathCalls)
	}
}

type lintOverlayTransitionFS struct {
	mockFS
	dir   string
	reads atomic.Int64
}

func (f *lintOverlayTransitionFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	return tspath.NormalizePath(path.AsString()) == f.dir
}

func (f *lintOverlayTransitionFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	if tspath.NormalizePath(path.AsString()) != f.dir {
		return vfs.Entries{}
	}
	if f.reads.Add(1) == 1 {
		return vfs.Entries{}
	}
	return vfs.Entries{Files: []string{"disk.ts"}}
}

func TestCachedLintTargetOverlayFSSingleObservationCompleteness(t *testing.T) {
	base := &lintOverlayTransitionFS{dir: "/repo/pkg"}
	fsys := newCachedLintTargetOverlayFS(base, map[string]string{
		"/repo/pkg/virtual.ts": "export {};",
	}, target.File{
		Path:          "/repo/pkg/virtual.ts",
		CanonicalPath: "/repo/pkg/virtual.ts",
	})

	got := hostfs.VFSGetAccessibleEntriesWithCompleteness(fsys, "/repo/pkg")
	if got.Complete || got.IsComplete() {
		t.Fatalf("expected incomplete listing from first observation, got %+v", got)
	}
	if !slices.Equal(got.Files, []string{"virtual.ts"}) {
		t.Fatalf("files = %v, want [virtual.ts]", got.Files)
	}
	if raw := hostfs.VFSGetAccessibleEntries(fsys, "/repo/pkg"); !slices.Equal(raw.Files, []string{"virtual.ts"}) {
		t.Fatalf("cached raw files = %v, want [virtual.ts]", raw.Files)
	}
	if reads := base.reads.Load(); reads != 1 {
		t.Fatalf("base reads = %d, want 1", reads)
	}
}

func TestLSPVFSWrappersPropagateHasOverlayPackageJSON(t *testing.T) {
	t.Parallel()

	base := &mockFS{}
	tgt := target.File{
		Path:          "/repo/pkg/index.ts",
		CanonicalPath: "/repo/pkg/index.ts",
	}
	plainFiles := map[string]string{
		"/repo/pkg/index.ts": "export {};",
	}
	pkgFiles := map[string]string{
		"/repo/pkg/index.ts":     "export {};",
		"/repo/pkg/package.json": `{"name":"pkg"}`,
	}

	plainOverlay := hostfs.NewOverlayVFS(base, plainFiles)
	pkgOverlay := hostfs.NewOverlayVFS(base, pkgFiles)

	var (
		nilSnapshot *configSnapshotFS
		nilFrozen   *frozenLintTargetOverlayFS
		nilCached   *cachedLintQueryFS
		nilTracking *lintTrackingFS
	)
	for _, candidate := range []vfs.FS{
		nilSnapshot,
		nilFrozen,
		nilCached,
		nilTracking,
		&lintTrackingFS{},
		newConfigSnapshotFS(plainOverlay),
		newFrozenLintTargetOverlayFS(base, plainFiles, tgt),
		newCachedLintQueryFS(plainOverlay),
		newCachedLintTargetOverlayFS(base, plainFiles, tgt),
		newLintTrackingFS(newFrozenLintTargetOverlayFS(base, plainFiles, tgt)),
	} {
		if hostfs.HasOverlayPackageJSON(candidate) {
			t.Fatalf("HasOverlayPackageJSON(%T) = true, want false", candidate)
		}
	}

	for _, tc := range []struct {
		name string
		fs   vfs.FS
	}{
		{"configSnapshotFS", newConfigSnapshotFS(pkgOverlay)},
		{"frozenLintTargetOverlayFS", newFrozenLintTargetOverlayFS(base, pkgFiles, tgt)},
		{"cachedLintQueryFS", newCachedLintQueryFS(pkgOverlay)},
		{"cachedLintTargetOverlayFS", newCachedLintTargetOverlayFS(base, pkgFiles, tgt)},
		{"lintTrackingFS", newLintTrackingFS(newFrozenLintTargetOverlayFS(base, pkgFiles, tgt))},
		{"nested_stack", newConfigSnapshotFS(newLintTrackingFS(newCachedLintTargetOverlayFS(base, pkgFiles, tgt)))},
	} {
		if !hostfs.HasOverlayPackageJSON(tc.fs) {
			t.Fatalf("%s: HasOverlayPackageJSON = false, want true", tc.name)
		}
	}

	// Mixed cycles passing through configSnapshotFS must respect the shared
	// depth bound rather than recursing infinitely.
	mixedBase := &lspBaseFSWrapper{FS: base}
	mixedSnap := newConfigSnapshotFS(mixedBase)
	mixedBase.base = mixedSnap

	selfSnap := newConfigSnapshotFS(base)
	selfSnap.FS = selfSnap

	for _, candidate := range []vfs.FS{
		newConfigSnapshotFS(plainOverlay),
		newFrozenLintTargetOverlayFS(base, plainFiles, tgt),
		newCachedLintQueryFS(plainOverlay),
		newCachedLintTargetOverlayFS(base, plainFiles, tgt),
		newLintTrackingFS(newFrozenLintTargetOverlayFS(base, plainFiles, tgt)),
	} {
		if !hostfs.HasVirtualOverlayEntries(candidate) {
			t.Fatalf("HasVirtualOverlayEntries(%T) = false, want true", candidate)
		}
	}

	for _, candidate := range []vfs.FS{
		nilSnapshot,
		nilFrozen,
		nilCached,
		nilTracking,
		&lintTrackingFS{},
		newConfigSnapshotFS(base),
		newCachedLintQueryFS(base),
		newLintTrackingFS(base),
	} {
		if hostfs.HasVirtualOverlayEntries(candidate) {
			t.Fatalf("HasVirtualOverlayEntries(%T) = true, want false", candidate)
		}
	}

	for _, candidate := range []vfs.FS{mixedBase, mixedSnap, selfSnap} {
		if hostfs.HasOverlayPackageJSON(candidate) {
			t.Fatalf("cyclic HasOverlayPackageJSON(%T) = true, want false", candidate)
		}
		if hostfs.HasVirtualOverlayEntries(candidate) {
			t.Fatalf("cyclic HasVirtualOverlayEntries(%T) = true, want false", candidate)
		}
	}

	// configSnapshotFS and cachedLintQueryFS serve already-cached listings without
	// triggering cold reads and stay bounded on cycles.
	dir, ok := hostfs.RootedDirectoryPath(tspath.NormalizePath(t.TempDir()))
	if !ok {
		t.Fatal("expected valid rooted temp dir")
	}
	cachedQuery := newCachedLintQueryFS(base)
	snap := newConfigSnapshotFS(cachedQuery)
	if _, hit := hostfs.CachedAccessibleEntriesWithCompleteness(snap, dir); hit {
		t.Fatal("cold configSnapshotFS(cachedLintQueryFS) must report cache miss")
	}
	_ = cachedQuery.GetAccessibleEntriesWithCompleteness(dir)
	if _, hit := hostfs.CachedAccessibleEntriesWithCompleteness(snap, dir); !hit {
		t.Fatal("warm configSnapshotFS(cachedLintQueryFS) must report cache hit")
	}
	if _, hit := hostfs.CachedAccessibleEntriesWithCompleteness(selfSnap, dir); hit {
		t.Fatal("cyclic configSnapshotFS must terminate and report cache miss")
	}
}

type lspBaseFSWrapper struct {
	vfs.FS
	base vfs.FS
}

func (f *lspBaseFSWrapper) BaseFS() vfs.FS { return f.base }
