package lsp

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/utils"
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
		nilTracking *lintTrackingFS
	)
	for _, candidate := range []vfs.FS{
		nilSnapshot,
		nilFrozen,
		nilTracking,
		&lintTrackingFS{},
		newConfigSnapshotFS(plainOverlay),
		newFrozenLintTargetOverlayFS(base, plainFiles, tgt),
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
		nilTracking,
		&lintTrackingFS{},
		newConfigSnapshotFS(base),
		newCachedLintTargetOverlayFS(base, nil, tgt),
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

	// configSnapshotFS and cachedLintTargetOverlayFS serve already-cached
	// listings without triggering cold reads and stay bounded on cycles.
	dir, ok := hostfs.RootedDirectoryPath(tspath.NormalizePath(t.TempDir()))
	if !ok {
		t.Fatal("expected valid rooted temp dir")
	}
	cachedOverlay := newCachedLintTargetOverlayFS(base, nil, tgt)
	snap := newConfigSnapshotFS(cachedOverlay)
	if _, hit := hostfs.CachedAccessibleEntriesWithCompleteness(snap, dir); hit {
		t.Fatal("cold configSnapshotFS(cachedLintTargetOverlayFS) must report cache miss")
	}
	_ = hostfs.GetAccessibleEntriesWithCompleteness(cachedOverlay, dir)
	if _, hit := hostfs.CachedAccessibleEntriesWithCompleteness(snap, dir); !hit {
		t.Fatal("warm configSnapshotFS(cachedLintTargetOverlayFS) must report cache hit")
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

type pathRecordingRealpathFS struct {
	vfs.FS
	mu            sync.Mutex
	realpathPaths []string
}

func (f *pathRecordingRealpathFS) Realpath(p tspath.RootedPath) tspath.RootedPath {
	f.mu.Lock()
	f.realpathPaths = append(f.realpathPaths, hostfs.NormalizeAbsoluteDrive(tspath.NormalizePath(p.AsString())))
	f.mu.Unlock()
	return f.FS.Realpath(p)
}

func (f *pathRecordingRealpathFS) reset() {
	f.mu.Lock()
	f.realpathPaths = nil
	f.mu.Unlock()
}

func (f *pathRecordingRealpathFS) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.realpathPaths)
}

func TestFrozenLintTargetOverlayFSBasenameFilterAndRealpathFastPath(t *testing.T) {
	t.Parallel()

	rawRoot := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(rawRoot); err == nil {
		rawRoot = resolved
	}
	normRoot := hostfs.NormalizeAbsoluteDrive(tspath.NormalizePath(rawRoot))
	realDir := filepath.Join(rawRoot, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	diskFileHost := filepath.Join(realDir, "disk.ts")
	if err := os.WriteFile(diskFileHost, []byte("export const disk = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkDirHost := filepath.Join(rawRoot, "link")
	if err := os.Symlink(realDir, linkDirHost); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	realDirNorm := tspath.ResolvePath(normRoot, "real")
	linkDirNorm := tspath.ResolvePath(normRoot, "link")
	realDisk := tspath.ResolvePath(realDirNorm, "disk.ts")
	linkDisk := tspath.ResolvePath(linkDirNorm, "disk.ts")
	realUnsaved := tspath.ResolvePath(realDirNorm, "unsaved.ts")
	linkUnsaved := tspath.ResolvePath(linkDirNorm, "unsaved.ts")
	realTarget := tspath.ResolvePath(realDirNorm, "target.ts")
	linkAliasTarget := tspath.ResolvePath(linkDirNorm, "alias-target.ts")

	t.Run("basename filter skips FreezeFileIdentity on missing unrelated probes", func(t *testing.T) {
		t.Parallel()
		spy := &pathRecordingRealpathFS{FS: osvfs.FS()}
		files := map[string]string{
			realUnsaved: utils.BOM + "export const unsaved = 1;\n",
			realTarget:  "export const target = 1;\n",
		}
		tgt := target.File{
			PathIdentity: config.PathIdentity{
				Path:          linkAliasTarget,
				CanonicalPath: realTarget,
			},
		}
		overlay := newFrozenLintTargetOverlayFS(spy, files, tgt)
		spy.reset()

		// Probing unrelated missing basenames must NOT walk ancestry via FreezeFileIdentity.
		missingPath := tspath.ResolvePath(linkDirNorm, "unrelated-missing.ts")
		rootedMissing := tspath.RootedFilePathFromAbsolute(missingPath)
		if overlay.FileExists(rootedMissing) {
			t.Fatal("FileExists(unrelated missing) = true, want false")
		}
		if _, ok := overlay.ReadFile(rootedMissing); ok {
			t.Fatal("ReadFile(unrelated missing) = true, want false")
		}
		if overlay.Stat(rootedMissing.AsPath()) != nil {
			t.Fatal("Stat(unrelated missing) != nil, want nil")
		}
		if hasBOM, err := overlay.ReadSourceBOM(missingPath); hasBOM || err != nil {
			t.Fatalf("ReadSourceBOM(unrelated missing) = (%v, %v), want (false, nil)", hasBOM, err)
		}
		for _, queried := range spy.snapshot() {
			if queried == linkDirNorm || queried == normRoot {
				t.Fatalf("unrelated basename probe walked parent directory %q via FreezeFileIdentity (all=%v)", queried, spy.snapshot())
			}
		}

		// Unsaved virtual file behind symlinked directory STILL resolves because
		// its basename ("unsaved.ts") is present in overlayBaseNames.
		rootedLinkUnsaved := tspath.RootedFilePathFromAbsolute(linkUnsaved)
		if !overlay.FileExists(rootedLinkUnsaved) {
			t.Fatal("FileExists(link/unsaved.ts) = false, want true")
		}
		if text, ok := overlay.ReadFile(rootedLinkUnsaved); !ok || text != "export const unsaved = 1;\n" {
			t.Fatalf("ReadFile(link/unsaved.ts) = (%q, %v), want unsaved content", text, ok)
		}
		if hasBOM, err := overlay.ReadSourceBOM(linkUnsaved); !hasBOM || err != nil {
			t.Fatalf("ReadSourceBOM(link/unsaved.ts) = (%v, %v), want (true, nil)", hasBOM, err)
		}

		// Frozen lexical target whose basename differs from CanonicalPath still
		// bypasses the basename filter via lexicalPathID/canonicalPathID.
		if !overlay.FileExists(tspath.RootedFilePathFromAbsolute(linkAliasTarget)) {
			t.Fatal("FileExists(frozen alias target) = false, want true")
		}
	})

	t.Run("Realpath fast-paths existing disk files and preserves unsaved virtual symlink resolution", func(t *testing.T) {
		t.Parallel()
		spy := &pathRecordingRealpathFS{FS: osvfs.FS()}
		// Put linkUnsaved directly in overlayFiles so fs.FS.Stat(linkUnsaved)
		// would be non-nil, proving Realpath stats overlay.BaseFS() rather than fs.FS.
		files := map[string]string{
			linkUnsaved: "export const unsaved = 1;\n",
			realTarget:  "export const target = 1;\n",
		}
		tgt := target.File{
			PathIdentity: config.PathIdentity{
				Path:          realTarget,
				CanonicalPath: realTarget,
			},
		}
		overlay := newFrozenLintTargetOverlayFS(spy, files, tgt)
		spy.reset()

		// Existing disk file resolves without walking its parent via FreezeFileIdentity.
		if got := hostfs.NormalizeAbsoluteDrive(overlay.Realpath(tspath.RootedPathFromAbsolute(realDisk)).AsString()); got != realDisk {
			t.Fatalf("Realpath(real/disk.ts) = %q, want %q", got, realDisk)
		}
		if slices.Contains(spy.snapshot(), realDirNorm) {
			t.Fatalf("Realpath(existing disk file) unexpectedly walked parent dir %q: %v", realDirNorm, spy.snapshot())
		}

		spy.reset()
		if got := hostfs.NormalizeAbsoluteDrive(overlay.Realpath(tspath.RootedPathFromAbsolute(linkDisk)).AsString()); got != realDisk {
			t.Fatalf("Realpath(link/disk.ts) = %q, want %q", got, realDisk)
		}
		if slices.Contains(spy.snapshot(), linkDirNorm) {
			t.Fatalf("Realpath(existing symlinked disk file) unexpectedly walked parent dir %q: %v", linkDirNorm, spy.snapshot())
		}

		// Unsaved virtual file behind symlinked directory MUST NOT take the disk
		// fast path even though fs.FS.Stat(linkUnsaved) is non-nil.
		if got := hostfs.NormalizeAbsoluteDrive(overlay.Realpath(tspath.RootedPathFromAbsolute(linkUnsaved)).AsString()); got != realUnsaved {
			t.Fatalf("Realpath(link/unsaved.ts) = %q, want %q", got, realUnsaved)
		}
	})

	t.Run("case-insensitive basename filter matches alternate casing", func(t *testing.T) {
		t.Parallel()
		base := &configBoundaryIdentityFS{
			FS:            &mockFS{},
			caseSensitive: false,
			realPaths: map[string]string{
				"/alias":             "/real",
				"/real/mixedcase.ts": "/real/MixedCase.ts",
			},
		}
		overlay := newFrozenLintTargetOverlayFS(base, map[string]string{
			"/real/MixedCase.ts": "export const mixed = 1;\n",
		}, target.File{
			PathIdentity: config.PathIdentity{
				Path:          "/real/target.ts",
				CanonicalPath: "/real/target.ts",
			},
		})
		if !overlay.FileExists("/alias/mixedcase.ts") {
			t.Fatal("case-insensitive FileExists(/alias/mixedcase.ts) = false, want true")
		}
	})
}
