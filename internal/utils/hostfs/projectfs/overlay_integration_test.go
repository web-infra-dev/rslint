package projectfs

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

type sharedDirectoryEntriesTestFS struct {
	vfs.FS
	entries     vfs.Entries
	dirExists   map[string]bool
	sensitivity tspath.CaseSensitivity
}

func (fs *sharedDirectoryEntriesTestFS) CaseSensitivity() tspath.CaseSensitivity {
	return fs.sensitivity
}

func (fs *sharedDirectoryEntriesTestFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	return fs.dirExists[tspath.NormalizePath(path.AsString())]
}

func (fs *sharedDirectoryEntriesTestFS) GetAccessibleEntries(tspath.RootedDirectoryPath) vfs.Entries {
	return fs.entries
}

type completenessForwardingTestFS struct {
	vfs.FS
}

func (f *completenessForwardingTestFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) hostfs.AccessibleDirectoryEntries {
	return hostfs.GetAccessibleEntriesWithCompleteness(f.FS, path)
}

type transitioningDirectoryEntriesTestFS struct {
	vfs.FS
	dir          string
	restore      bool
	reads        atomic.Int64
	laterEntries vfs.Entries
	dirExists    bool
}

func (f *transitioningDirectoryEntriesTestFS) CaseSensitivity() tspath.CaseSensitivity {
	return tspath.CaseSensitive
}

func (f *transitioningDirectoryEntriesTestFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	return tspath.NormalizePath(path.AsString()) == f.dir && f.dirExists
}

func (f *transitioningDirectoryEntriesTestFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	if tspath.NormalizePath(path.AsString()) != f.dir {
		return vfs.Entries{}
	}
	read := f.reads.Add(1)
	if f.restore && read > 1 {
		return f.laterEntries
	}
	return vfs.Entries{}
}

type baseOnlyTestFS struct {
	vfs.FS
	base vfs.FS
}

func (f *baseOnlyTestFS) BaseFS() vfs.FS { return f.base }

type snapshotProviderTestFS struct {
	vfs.FS
	inner vfs.FS
}

func (f *snapshotProviderTestFS) SourceSnapshotFS() vfs.FS { return f.inner }

type customManifestCheckTestFS struct {
	vfs.FS
	inner vfs.FS
}

var _ hostfs.OverlayProbeFS = (*customManifestCheckTestFS)(nil)

func (f *customManifestCheckTestFS) ProbeOverlay(probe hostfs.OverlayProbe) bool {
	return probe.Has(f.inner)
}

func TestProjectFSOverlayCompletenessIntegration(t *testing.T) {
	t.Parallel()

	t.Run("BundledFS(CachedFS(overlay)) live and snapshot parity", func(t *testing.T) {
		t.Parallel()
		assertWrappedParity := func(t *testing.T, base vfs.FS, virtualFiles map[string]string, dirs []string) {
			t.Helper()
			live := hostfs.NewTypedOverlayVFS(base, maps.Clone(virtualFiles))
			snapshot := hostfs.NewTypedOverlayVFS(base, virtualFiles).Snapshot()
			wrappedLive := BundledFS(CachedFS(live))
			wrappedSnapshot := BundledFS(CachedFS(snapshot))
			for _, dir := range dirs {
				want := hostfs.VFSGetAccessibleEntriesWithCompleteness(wrappedLive, dir)
				got := hostfs.VFSGetAccessibleEntriesWithCompleteness(wrappedSnapshot, dir)
				if got.Complete != want.Complete ||
					!slices.Equal(got.Files, want.Files) ||
					!slices.Equal(got.Directories, want.Directories) {
					t.Errorf("wrapped VFSGetAccessibleEntriesWithCompleteness(%q): snapshot=%+v, live=%+v", dir, got, want)
				}
			}
		}

		t.Run("nested dirs, UNC, and Windows drive case", func(t *testing.T) {
			t.Parallel()
			virtualFiles := map[string]string{
				"/repo/a/b/c/deep.ts":         "export const deep = 1;",
				"/repo/a/sibling.ts":          "export const sibling = 1;",
				"C:/WinRepo/Src/Upper.ts":     "export const upper = 1;",
				"//server/share/pkg/index.ts": "export const unc = 1;",
			}
			base := &sharedDirectoryEntriesTestFS{
				sensitivity: tspath.CaseSensitive,
				dirExists:   map[string]bool{"/repo/disk-only": true},
				entries:     vfs.Entries{Files: []string{"base.ts"}, Directories: []string{"disk-only"}},
			}
			assertWrappedParity(t, base, virtualFiles, []string{
				"/", "/repo", "/repo/a", "/repo/a/b/c", "/repo/disk-only", "C:/WinRepo/Src", "//server/share/pkg",
			})
		})

		t.Run("case-insensitive and case-sensitive merged entries", func(t *testing.T) {
			t.Parallel()
			virtualFiles := map[string]string{
				"/repo/Entry.ts":   "",
				"/repo/disk-00.ts": "",
				"/repo/Src/a.ts":   "",
				"/repo/Lib/b.ts":   "",
			}
			for _, cs := range []tspath.CaseSensitivity{tspath.CaseSensitive, tspath.CaseInsensitive} {
				base := &sharedDirectoryEntriesTestFS{
					sensitivity: cs,
					dirExists:   map[string]bool{"/repo": true, "/repo/src": true},
					entries: vfs.Entries{
						Files:       []string{"A.js", "a.d.ts", "disk-00.ts", "entry.ts"},
						Directories: []string{"src", "lib"},
					},
				}
				assertWrappedParity(t, base, maps.Clone(virtualFiles), []string{
					"/", "/repo", "/Repo", "/repo/Src", "/repo/src",
				})
			}
		})

		t.Run("encoded dynamic URI paths", func(t *testing.T) {
			t.Parallel()
			virtualFiles := map[string]string{
				"^/~ts-uri~/custom/ts-nul-authority/src/app.ts": "export const value = 1;",
				"^/tsconfig.json":                               `{"include":["**/*.ts"]}`,
			}
			base := &sharedDirectoryEntriesTestFS{sensitivity: tspath.CaseSensitive}
			assertWrappedParity(t, base, virtualFiles, []string{
				"^/",
				"^/~ts-uri~",
				"^/~ts-uri~/",
				"^/~ts-uri~/custom",
				"^/~ts-uri~/custom/",
				"^/~ts-uri~/custom/ts-nul-authority",
				"^/~ts-uri~/custom/ts-nul-authority/",
				"^/~ts-uri~/custom/ts-nul-authority/src",
				"^/~ts-uri~/custom/ts-nul-authority/src/",
				"^/~ts-uri~/other",
				"^/~ts-uri~/custom/other",
			})
		})
	})

	t.Run("overlay over existing empty or unreadable base directory wrapped in BundledFS(CachedFS)", func(t *testing.T) {
		t.Parallel()
		base := &sharedDirectoryEntriesTestFS{
			dirExists: map[string]bool{"/repo/pkg": true},
		}
		overlay := hostfs.NewTypedOverlayVFS(base, map[string]string{
			"/repo/pkg/virtual.ts":    "export {};",
			"/repo/pkg/sub/nested.ts": "export {};",
			"/repo/virtual-only/a.ts": "export {};",
		})
		snap := overlay.Snapshot()

		for _, wrapped := range []vfs.FS{BundledFS(CachedFS(overlay)), BundledFS(CachedFS(snap))} {
			if got := hostfs.VFSGetAccessibleEntriesWithCompleteness(wrapped, "/repo/pkg"); got.IsComplete() {
				t.Fatalf("%T over existing empty base dir must be incomplete: %+v", wrapped, got)
			}
			if got := hostfs.VFSGetAccessibleEntriesWithCompleteness(wrapped, "/repo/virtual-only"); !got.IsComplete() {
				t.Fatalf("%T over purely virtual dir must be complete: %+v", wrapped, got)
			}
		}

		// DirectoryEntriesComplete unwraps bomTrackingDiskFS / cachedBOMSourceFS / bundledBOMSourceFS.
		rootedPkg := tspath.RootedDirectoryPathFromAbsolute("/repo/pkg")
		sampleEntries := vfs.Entries{Files: []string{"virtual.ts"}}
		for _, wrapped := range []vfs.FS{
			CachedFS(overlay),
			BundledFS(overlay),
			BundledFS(CachedFS(overlay)),
			newBOMTrackingDiskFS(overlay, nil),
		} {
			if hostfs.DirectoryEntriesComplete(wrapped, rootedPkg, sampleEntries) {
				t.Fatalf("DirectoryEntriesComplete(%T) over existing empty base must be false", wrapped)
			}
		}
	})

	t.Run("overlay over readable non-empty base directory wrapped in BundledFS(CachedFS)", func(t *testing.T) {
		t.Parallel()
		base := &sharedDirectoryEntriesTestFS{
			entries:   vfs.Entries{Files: []string{"disk.ts"}},
			dirExists: map[string]bool{"/repo/pkg": true},
		}
		overlay := hostfs.NewTypedOverlayVFS(base, map[string]string{
			"/repo/pkg/virtual.ts": "export {};",
		})
		for _, candidate := range []vfs.FS{BundledFS(CachedFS(overlay)), BundledFS(CachedFS(overlay.Snapshot()))} {
			got := hostfs.VFSGetAccessibleEntriesWithCompleteness(candidate, "/repo/pkg")
			if !got.IsComplete() || !slices.Equal(got.Files, []string{"disk.ts", "virtual.ts"}) {
				t.Fatalf("%T readable base + overlay = %+v", candidate, got)
			}
		}

		overwrite := hostfs.NewTypedOverlayVFS(base, map[string]string{
			"/repo/pkg/disk.ts": "edited",
		})
		for _, candidate := range []vfs.FS{BundledFS(CachedFS(overwrite)), BundledFS(CachedFS(overwrite.Snapshot()))} {
			if gotOverwrite := hostfs.VFSGetAccessibleEntriesWithCompleteness(candidate, "/repo/pkg"); !gotOverwrite.IsComplete() {
				t.Fatalf("%T overwriting readable base file must stay complete: %+v", candidate, gotOverwrite)
			}
		}
	})

	t.Run("nested overlays wrapped in BundledFS(CachedFS) preserve incompleteness", func(t *testing.T) {
		t.Parallel()
		base := &sharedDirectoryEntriesTestFS{
			dirExists: map[string]bool{"/repo/pkg": true},
		}
		inner := hostfs.NewTypedOverlayVFS(base, map[string]string{"/repo/pkg/a.ts": ""})
		outer := hostfs.NewTypedOverlayVFS(inner, map[string]string{"/repo/pkg/b.ts": ""})
		for _, candidate := range []vfs.FS{BundledFS(CachedFS(outer)), BundledFS(CachedFS(outer.Snapshot()))} {
			got := hostfs.VFSGetAccessibleEntriesWithCompleteness(candidate, "/repo/pkg")
			if got.IsComplete() {
				t.Fatalf("%T nested overlay over existing empty base must be incomplete: %+v", candidate, got)
			}
			if !slices.Equal(got.Files, []string{"a.ts", "b.ts"}) {
				t.Fatalf("%T nested overlay files = %v", candidate, got.Files)
			}
		}

		virtualInner := hostfs.NewTypedOverlayVFS(base, map[string]string{"/repo/virtual/a.ts": ""})
		virtualOuter := hostfs.NewTypedOverlayVFS(virtualInner, map[string]string{"/repo/virtual/b.ts": ""})
		for _, candidate := range []vfs.FS{BundledFS(CachedFS(virtualOuter)), BundledFS(CachedFS(virtualOuter.Snapshot()))} {
			got := hostfs.VFSGetAccessibleEntriesWithCompleteness(candidate, "/repo/virtual")
			if !got.IsComplete() {
				t.Fatalf("%T nested purely virtual overlay must be complete: %+v", candidate, got)
			}
		}
	})

	t.Run("AccessibleDirectoryEntriesFS wrapper under BundledFS(CachedFS)", func(t *testing.T) {
		t.Parallel()
		base := &sharedDirectoryEntriesTestFS{
			dirExists: map[string]bool{"/repo/pkg": true},
		}
		for _, overlay := range []*hostfs.OverlayVFS{
			hostfs.NewTypedOverlayVFS(base, map[string]string{
				"/repo/pkg/virtual.ts":    "export {};",
				"/repo/virtual-only/a.ts": "export {};",
			}),
			hostfs.NewTypedOverlayVFS(base, map[string]string{
				"/repo/pkg/virtual.ts":    "export {};",
				"/repo/virtual-only/a.ts": "export {};",
			}).Snapshot(),
		} {
			forwarded := &completenessForwardingTestFS{FS: overlay}
			outer := hostfs.NewTypedOverlayVFS(forwarded, map[string]string{
				"/repo/pkg/outer.ts":      "export {};",
				"/repo/virtual-only/b.ts": "export {};",
			})
			for _, candidate := range []vfs.FS{
				BundledFS(CachedFS(forwarded)),
				BundledFS(CachedFS(outer)),
				BundledFS(CachedFS(outer.Snapshot())),
			} {
				if got := hostfs.VFSGetAccessibleEntriesWithCompleteness(candidate, "/repo/pkg"); got.IsComplete() {
					t.Fatalf("%T over existing empty base dir must be incomplete: %+v", candidate, got)
				}
				if got := hostfs.VFSGetAccessibleEntriesWithCompleteness(candidate, "/repo/virtual-only"); !got.IsComplete() {
					t.Fatalf("%T over purely virtual dir must be complete: %+v", candidate, got)
				}
			}
		}

		readableBase := &sharedDirectoryEntriesTestFS{
			entries:   vfs.Entries{Files: []string{"disk.ts"}},
			dirExists: map[string]bool{"/repo/pkg": true},
		}
		readableOverlay := hostfs.NewTypedOverlayVFS(readableBase, map[string]string{
			"/repo/pkg/virtual.ts": "export {};",
		})
		forwardedReadable := &completenessForwardingTestFS{FS: readableOverlay}
		got := hostfs.VFSGetAccessibleEntriesWithCompleteness(BundledFS(CachedFS(forwardedReadable)), "/repo/pkg")
		if !got.IsComplete() || !slices.Equal(got.Files, []string{"disk.ts", "virtual.ts"}) {
			t.Fatalf("BundledFS(CachedFS(forwardedReadable)) = %+v", got)
		}
	})

	t.Run("real execute-only directory with overlay reports incomplete", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("execute-only directory test requires non-root Unix")
		}
		root := t.TempDir()
		pkgDir := filepath.Join(root, "pkg")
		if err := os.MkdirAll(pkgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pkgDir, "disk.ts"), []byte("export {};"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(pkgDir, 0o111); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(pkgDir, 0o755) })
		if _, err := os.ReadDir(pkgDir); !os.IsPermission(err) {
			t.Skip("filesystem does not enforce execute-only directories")
		}

		normPkg := tspath.NormalizePath(pkgDir)
		overlay := hostfs.NewTypedOverlayVFS(NewCachedDiskFS(), map[string]string{
			tspath.CombinePaths(normPkg, "virtual.ts"): "export {};",
		})
		for _, candidate := range []vfs.FS{overlay, overlay.Snapshot()} {
			got := hostfs.VFSGetAccessibleEntriesWithCompleteness(candidate, normPkg)
			if got.IsComplete() {
				t.Fatalf("%T execute-only disk dir with overlay must be incomplete: %+v", candidate, got)
			}
			if !slices.Equal(got.Files, []string{"virtual.ts"}) {
				t.Fatalf("%T execute-only disk dir overlay files = %v, want [virtual.ts]", candidate, got.Files)
			}
		}
	})

	t.Run("cached overlay binds entries and completeness to one observation without retrying", func(t *testing.T) {
		t.Parallel()

		for _, indexed := range []bool{false, true} {
			for _, restore := range []bool{false, true} {
				for _, entriesFirst := range []bool{false, true} {
					name := fmt.Sprintf("indexed=%v/restore=%v/entriesFirst=%v", indexed, restore, entriesFirst)
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						base := &transitioningDirectoryEntriesTestFS{
							dir:          "/repo/pkg",
							restore:      restore,
							laterEntries: vfs.Entries{Files: []string{"disk.ts", ".gitignore"}},
							dirExists:    true,
						}
						overlay := hostfs.NewTypedOverlayVFS(base, map[string]string{
							"/repo/pkg/virtual.ts": "export {};",
						})
						if indexed {
							overlay = overlay.Snapshot()
						}
						wrapped := BundledFS(CachedFS(overlay))

						if entriesFirst {
							raw := hostfs.VFSGetAccessibleEntries(wrapped, "/repo/pkg")
							if !slices.Equal(raw.Files, []string{"virtual.ts"}) {
								t.Fatalf("initial GetAccessibleEntries = %+v, want [virtual.ts]", raw)
							}
						}

						got := hostfs.VFSGetAccessibleEntriesWithCompleteness(wrapped, "/repo/pkg")
						if got.Complete || got.IsComplete() {
							t.Fatalf("first observation over unreadable base must stay incomplete: %+v", got)
						}
						if !slices.Equal(got.Files, []string{"virtual.ts"}) {
							t.Fatalf("files = %v, want [virtual.ts]", got.Files)
						}
						if reads := base.reads.Load(); reads != 1 {
							t.Fatalf("underlying reads after first listing = %d, want 1", reads)
						}

						// Repeated reads through both entrypoints hit the same cached observation.
						again := hostfs.VFSGetAccessibleEntriesWithCompleteness(wrapped, "/repo/pkg")
						rawAgain := hostfs.VFSGetAccessibleEntries(wrapped, "/repo/pkg")
						if again.Complete || !slices.Equal(again.Files, []string{"virtual.ts"}) || !slices.Equal(rawAgain.Files, []string{"virtual.ts"}) {
							t.Fatalf("cached repeat mismatch: withCompleteness=%+v raw=%+v", again, rawAgain)
						}
						if reads := base.reads.Load(); reads != 1 {
							t.Fatalf("underlying reads after cached repeats = %d, want 1", reads)
						}

						// DirectoryEntriesComplete never re-reads the base or wrapper.
						rootedDir := tspath.RootedDirectoryPathFromAbsolute("/repo/pkg")
						if hostfs.DirectoryEntriesComplete(overlay, rootedDir, got.Entries) {
							t.Fatal("DirectoryEntriesComplete must not re-read overlay base to mark stale entries complete")
						}
						if hostfs.DirectoryEntriesComplete(&completenessForwardingTestFS{FS: overlay}, rootedDir, got.Entries) {
							t.Fatal("DirectoryEntriesComplete must not re-read AccessibleDirectoryEntriesFS")
						}
						if reads := base.reads.Load(); reads != 1 {
							t.Fatalf("DirectoryEntriesComplete caused extra base reads: %d, want 1", reads)
						}

						// Invalidating or advancing the cached view observes the new state cleanly.
						next := hostfs.NextSourceFS(wrapped)
						nextGot := hostfs.VFSGetAccessibleEntriesWithCompleteness(next, "/repo/pkg")
						if restore {
							if !nextGot.IsComplete() || !slices.Equal(nextGot.Files, []string{".gitignore", "disk.ts", "virtual.ts"}) {
								t.Fatalf("NextSourceFS after restore = %+v", nextGot)
							}
						} else if nextGot.IsComplete() || !slices.Equal(nextGot.Files, []string{"virtual.ts"}) {
							t.Fatalf("NextSourceFS without restore = %+v", nextGot)
						}
						if reads := base.reads.Load(); reads != 2 {
							t.Fatalf("reads after NextSourceFS = %d, want 2", reads)
						}

						hostfs.InvalidateSourceFS(wrapped, false)
						refreshed := hostfs.VFSGetAccessibleEntriesWithCompleteness(wrapped, "/repo/pkg")
						if restore && !refreshed.IsComplete() {
							t.Fatalf("InvalidateSourceFS did not refresh completeness: %+v", refreshed)
						}
						if reads := base.reads.Load(); reads != 3 {
							t.Fatalf("reads after InvalidateSourceFS = %d, want 3", reads)
						}
					})
				}
			}
		}
	})

	t.Run("bundled paths report completeness without consulting base", func(t *testing.T) {
		t.Parallel()
		if !bundled.Embedded {
			t.Skip("requires embedded bundled libs")
		}
		base := &transitioningDirectoryEntriesTestFS{dir: "/repo/pkg"}
		fsys := BundledFS(CachedFS(base))

		libs := hostfs.VFSGetAccessibleEntriesWithCompleteness(fsys, bundled.LibPath().AsString())
		if !libs.IsComplete() || len(libs.Files) == 0 {
			t.Fatalf("bundled libs completeness = %+v", libs)
		}
		if !hostfs.DirectoryEntriesComplete(fsys, bundled.LibPath(), libs.Entries) {
			t.Fatal("DirectoryEntriesComplete must report true for bundled paths")
		}
		missing := hostfs.VFSGetAccessibleEntriesWithCompleteness(fsys, "bundled:///nonexistent")
		if missing.Complete || missing.IsComplete() || len(missing.Files) != 0 || len(missing.Directories) != 0 {
			t.Fatalf("bundled nonexistent completeness = %+v", missing)
		}
		if reads := base.reads.Load(); reads != 0 {
			t.Fatalf("bundled queries consulted base %d times, want 0", reads)
		}
	})
}

func TestProjectFSOverlayProbeIntegration(t *testing.T) {
	t.Parallel()

	t.Run("typed-nil BOM/cached/bundled wrappers and plain NewCachedDiskFS", func(t *testing.T) {
		t.Parallel()
		var (
			nilCached  *cachedBOMSourceFS
			nilBundled *bundledBOMSourceFS
			nilBOM     *bomTrackingDiskFS
		)
		rootedDir := tspath.RootedDirectoryPathFromAbsolute("/repo/pkg")
		sampleEntries := vfs.Entries{Files: []string{"a.ts"}}
		for _, candidate := range []vfs.FS{
			nilCached,
			nilBundled,
			nilBOM,
			NewCachedDiskFS(),
		} {
			if hostfs.HasOverlayPackageJSON(candidate) {
				t.Fatalf("HasOverlayPackageJSON(%T) = true, want false", candidate)
			}
			if hostfs.HasVirtualOverlayEntries(candidate) {
				t.Fatalf("HasVirtualOverlayEntries(%T) = true, want false", candidate)
			}
		}
		for _, typedNil := range []vfs.FS{nilCached, nilBundled, nilBOM} {
			if hostfs.DirectoryEntriesComplete(typedNil, rootedDir, sampleEntries) {
				t.Fatalf("DirectoryEntriesComplete(%T) = true, want false", typedNil)
			}
			if hostfs.SupportsCachedDirectoryEntries(typedNil) {
				t.Fatalf("SupportsCachedDirectoryEntries(%T) = true, want false", typedNil)
			}
		}
		// Non-nil wrappers with nil backing fields fail closed without panicking,
		// both directly and when wrapped in live or snapshotted OverlayVFS.
		nilBackedCached := &cachedBOMSourceFS{}
		nilBackedBundled := &bundledBOMSourceFS{}
		nilBackedBOM := &bomTrackingDiskFS{}
		mixedEntries := vfs.Entries{Files: []string{"a.ts", "virtual.ts"}}
		for _, wrapper := range []vfs.FS{nilBackedCached, nilBackedBundled, nilBackedBOM} {
			if hostfs.DirectoryEntriesComplete(wrapper, rootedDir, sampleEntries) {
				t.Fatalf("DirectoryEntriesComplete(%T) = true, want false (fail closed)", wrapper)
			}
			liveOverlay := hostfs.NewTypedOverlayVFS(wrapper, map[string]string{
				"/repo/pkg/virtual.ts": "",
			})
			if hostfs.DirectoryEntriesComplete(liveOverlay, rootedDir, mixedEntries) {
				t.Fatalf("DirectoryEntriesComplete(liveOverlay(%T)) = true, want false", wrapper)
			}
			if hostfs.DirectoryEntriesComplete(liveOverlay.Snapshot(), rootedDir, mixedEntries) {
				t.Fatalf("DirectoryEntriesComplete(snapshotOverlay(%T)) = true, want false", wrapper)
			}
		}
		if hostfs.SupportsCachedDirectoryEntries(nilBackedBundled) || hostfs.SupportsCachedDirectoryEntries(nilBackedBOM) {
			t.Fatal("nil-backed bundled/BOM wrappers must not report cached directory entries")
		}
		if !hostfs.SupportsCachedDirectoryEntries(nilBackedCached) {
			t.Fatal("cachedBOMSourceFS implements CachedAccessibleDirectoryEntriesFS directly")
		}
		if !hostfs.SupportsCachedDirectoryEntries(NewCachedDiskFS()) {
			t.Fatal("SupportsCachedDirectoryEntries(NewCachedDiskFS()) = false, want true")
		}
		if hostfs.SupportsCachedDirectoryEntries(BundledFS(osvfs.FS())) {
			t.Fatal("SupportsCachedDirectoryEntries(BundledFS(osvfs.FS())) = true, want false")
		}
	})

	t.Run("matches package.json case-insensitively across projectfs wrappers", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name  string
			files map[string]string
			want  bool
		}{
			{name: "empty", files: map[string]string{}, want: false},
			{name: "source_only", files: map[string]string{"/repo/src/a.ts": "export {};"}, want: false},
			{name: "lowercase", files: map[string]string{"/repo/src/pkg/package.json": "{}"}, want: true},
			{name: "mixed_case", files: map[string]string{"/repo/src/Pkg/Package.JSON": "{}"}, want: true},
		}

		for _, tc := range cases {
			for _, indexed := range []bool{false, true} {
				overlay := hostfs.NewTypedOverlayVFS(osvfs.FS(), tc.files)
				if indexed {
					overlay = overlay.Snapshot()
				}
				candidates := []struct {
					label string
					fs    vfs.FS
				}{
					{"cached", CachedFS(overlay)},
					{"bundled", BundledFS(overlay)},
					{"bundled_cached", BundledFS(CachedFS(overlay))},
					{"bom_tracking", newBOMTrackingDiskFS(overlay, nil)},
					{"snapshot_provider", &snapshotProviderTestFS{FS: osvfs.FS(), inner: CachedFS(overlay)}},
					{"base_provider", &baseOnlyTestFS{FS: osvfs.FS(), base: BundledFS(overlay)}},
					{"custom_checker", &customManifestCheckTestFS{FS: osvfs.FS(), inner: BundledFS(CachedFS(overlay))}},
				}
				for _, candidate := range candidates {
					if got := hostfs.HasOverlayPackageJSON(candidate.fs); got != tc.want {
						t.Fatalf("%s indexed=%v %s: HasOverlayPackageJSON = %v, want %v", tc.name, indexed, candidate.label, got, tc.want)
					}
				}
			}
		}
	})

	t.Run("nested overlay recurses into base and keeps SourceSnapshotIdentity separate", func(t *testing.T) {
		t.Parallel()
		inner := hostfs.NewTypedOverlayVFS(osvfs.FS(), map[string]string{
			"/repo/src/Pkg/package.json": `{"name":"upper"}`,
		})
		cachedInner := CachedFS(inner)
		bundledInner := BundledFS(inner)
		bomInner := newBOMTrackingDiskFS(inner, nil)
		if hostfs.SourceSnapshotIdentity(cachedInner) == inner {
			t.Fatal("CachedFS must not expose underlying OverlayVFS through SourceSnapshotIdentity")
		}
		if hostfs.SourceSnapshotIdentity(bundledInner) == inner {
			t.Fatal("BundledFS must not expose underlying OverlayVFS through SourceSnapshotIdentity")
		}
		if hostfs.SourceSnapshotIdentity(bomInner) == inner {
			t.Fatal("bomTrackingDiskFS must not expose underlying OverlayVFS through SourceSnapshotIdentity")
		}
		outer := hostfs.NewTypedOverlayVFS(BundledFS(CachedFS(inner)), map[string]string{
			"/repo/src/a.ts": "export {};",
		})
		for _, candidate := range []vfs.FS{outer, outer.Snapshot(), BundledFS(CachedFS(outer.Snapshot()))} {
			if !hostfs.HasOverlayPackageJSON(candidate) {
				t.Fatalf("nested HasOverlayPackageJSON(%T) = false, want true", candidate)
			}
		}
	})

	t.Run("HasVirtualOverlayEntries traverses projectfs wrappers", func(t *testing.T) {
		t.Parallel()
		plainOverlay := hostfs.NewTypedOverlayVFS(osvfs.FS(), map[string]string{
			"/repo/src/index.ts": "export {};",
		})
		for _, candidate := range []vfs.FS{
			CachedFS(plainOverlay),
			BundledFS(plainOverlay),
			BundledFS(CachedFS(plainOverlay.Snapshot())),
			newBOMTrackingDiskFS(plainOverlay, nil),
		} {
			if !hostfs.HasVirtualOverlayEntries(candidate) {
				t.Fatalf("HasVirtualOverlayEntries(%T) = false, want true", candidate)
			}
		}
	})
}
