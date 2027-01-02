package hostfs

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/utils/sourcebom"
)

type sharedDirectoryEntriesFS struct {
	vfs.FS
	entries     vfs.Entries
	dirExists   map[string]bool
	sensitivity tspath.CaseSensitivity
}

func (fs *sharedDirectoryEntriesFS) CaseSensitivity() tspath.CaseSensitivity {
	return fs.sensitivity
}

func (fs *sharedDirectoryEntriesFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	return fs.dirExists[tspath.NormalizePath(path.AsString())]
}

func (fs *sharedDirectoryEntriesFS) GetAccessibleEntries(tspath.RootedDirectoryPath) vfs.Entries {
	return fs.entries
}

func TestOverlayVFSDirectoryEntriesDoNotMutateBase(t *testing.T) {
	t.Parallel()
	files := []string{"disk.ts", "file sentinel"}
	directories := []string{"disk-dir", "directory sentinel"}
	base := &sharedDirectoryEntriesFS{entries: vfs.Entries{
		Files:       files[:1],
		Directories: directories[:1],
	}}
	overlay := NewOverlayVFS(base, map[string]string{
		"/repo/disk.ts":               "edited",
		"/repo/disk-dir/add.ts":       "new",
		"/repo/virtual-dir/add.ts":    "new",
		"/repo/virtual.ts":            "export {};",
		"/repo/virtual-dir/source.ts": "export {};",
	})
	entries := overlay.GetAccessibleEntries("/repo")
	if !slices.Equal(entries.Files, []string{"disk.ts", "virtual.ts"}) ||
		!slices.Equal(entries.Directories, []string{"disk-dir", "virtual-dir"}) {
		t.Fatalf("overlay entries = %+v", entries)
	}
	// A declaration must precede its JavaScript sibling whether it was
	// edited in place or newly created in the overlay.
	for _, disk := range [][]string{{"foo.d.ts", "foo.js"}, {"foo.js"}} {
		base.entries.Files = disk
		overlay := NewOverlayVFS(base, map[string]string{"/repo/foo.d.ts": "export {}"})
		if got := overlay.GetAccessibleEntries("/repo").Files; !slices.Equal(got, []string{"foo.d.ts", "foo.js"}) {
			t.Fatalf("base %v, overlay files = %v", disk, got)
		}
	}
	base.sensitivity = tspath.CaseInsensitive
	base.entries = vfs.Entries{Files: []string{"A.js", "a.d.ts", "entry.ts"}, Directories: []string{"src"}}
	aliases := NewOverlayVFS(base, map[string]string{"/repo/Entry.ts": "", "/repo/Src/new.ts": "", "/repo/unused.txt": ""})
	got := aliases.GetAccessibleEntries("/repo")
	if !slices.Equal(got.Files, []string{"A.js", "a.d.ts", "entry.ts", "Entry.ts", "unused.txt"}) || !slices.Equal(got.Directories, []string{"src", "Src"}) {
		t.Fatalf("virtual aliases shadow disk entries: %+v", got)
	}
	if files[1] != "file sentinel" || directories[1] != "directory sentinel" {
		t.Fatal("overlay entries overwrote the backing filesystem's shared slices")
	}
}

type stubOverlayBaseFS struct {
	vfs.FS
	sensitivity tspath.CaseSensitivity
	dirs        map[string]bool
	entries     map[string]vfs.Entries
	files       map[string]string
	realPaths   map[string]string
	realpathN   int
}

func (f *stubOverlayBaseFS) CaseSensitivity() tspath.CaseSensitivity {
	return f.sensitivity
}

func (f *stubOverlayBaseFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	return f.dirs[tspath.NormalizePath(path.AsString())]
}

func (f *stubOverlayBaseFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	return f.entries[tspath.NormalizePath(path.AsString())]
}

func (f *stubOverlayBaseFS) FileExists(path tspath.RootedFilePath) bool {
	_, ok := f.files[path.AsString()]
	return ok
}

func (f *stubOverlayBaseFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	src, ok := f.files[path.AsString()]
	return src, ok
}

func (f *stubOverlayBaseFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	f.realpathN++
	if rp, ok := f.realPaths[path.AsString()]; ok {
		return tspath.RootedPathFromAbsolute(rp)
	}
	return path
}

func assertOverlayParity(
	t *testing.T,
	live *OverlayVFS,
	snapshot *OverlayVFS,
	queries []tspath.RootedDirectoryPath,
) {
	t.Helper()
	for _, dir := range queries {
		wantExists := live.DirectoryExists(dir)
		gotExists := snapshot.DirectoryExists(dir)
		if gotExists != wantExists {
			t.Errorf("DirectoryExists(%q): snapshot=%v, live=%v", dir, gotExists, wantExists)
		}
		wantEntries := live.GetAccessibleEntries(dir)
		gotEntries := snapshot.GetAccessibleEntries(dir)
		if !slices.Equal(gotEntries.Files, wantEntries.Files) {
			t.Errorf("GetAccessibleEntries(%q).Files:\n  snapshot = %v\n  live     = %v", dir, gotEntries.Files, wantEntries.Files)
		}
		if !slices.Equal(gotEntries.Directories, wantEntries.Directories) {
			t.Errorf("GetAccessibleEntries(%q).Directories:\n  snapshot = %v\n  live     = %v", dir, gotEntries.Directories, wantEntries.Directories)
		}
		wantComplete := VFSGetAccessibleEntriesWithCompleteness(live, dir.AsString())
		gotComplete := VFSGetAccessibleEntriesWithCompleteness(snapshot, dir.AsString())
		if gotComplete.Complete != wantComplete.Complete ||
			!slices.Equal(gotComplete.Files, wantComplete.Files) ||
			!slices.Equal(gotComplete.Directories, wantComplete.Directories) {
			t.Errorf("VFSGetAccessibleEntriesWithCompleteness(%q): snapshot=%+v, live=%+v", dir, gotComplete, wantComplete)
		}
	}
}

func TestOverlayVFSSnapshotParityWithLive(t *testing.T) {
	t.Parallel()

	t.Run("nested dirs, edge keys, UNC, and Windows drive case", func(t *testing.T) {
		t.Parallel()
		virtualFiles := map[string]string{
			"/repo/a/b/c/deep.ts":         "export const deep = 1;",
			"/repo/a/sibling.ts":          "export const sibling = 1;",
			"/repo/item":                  "export const itemFile = 1;",
			"/repo/item/nested.ts":        "export const itemNested = 1;",
			"/repo//double.ts":            "export const dbl = 1;",
			"/repo/trailing/":             "export const trailing = 1;",
			"C:/WinRepo/Src/Upper.ts":     "export const upper = 1;",
			"c:/WinRepo/Src/Lower.ts":     "export const lower = 1;",
			"C:/WinRepo/Src/Dup.ts":       "export const dupUpper = 1;",
			"c:/WinRepo/Src/Dup.ts":       "export const dupLower = 1;",
			"C:/WinRepo/Nested/Sub/x.ts":  "export const nested = 1;",
			"//server/share/pkg/index.ts": "export const unc = 1;",
			"file:///c:/UrlRepo/a.ts":     "export const url = 1;",
			"^/untitled/a.ts":             "export const untitled = 1;",
			"relative-no-slash.ts":        "export const rel = 1;",
			"":                            "empty",
		}
		base := &stubOverlayBaseFS{
			sensitivity: tspath.CaseSensitive,
			dirs: map[string]bool{
				"/repo/disk-only": true,
				"c:/WinRepo/Disk": true,
			},
			entries: map[string]vfs.Entries{
				"/repo": {
					Files:       []string{"base.ts"},
					Directories: []string{"disk-only"},
				},
				"/repo/a": {
					Files:       []string{"sibling.ts", "existing.ts"},
					Directories: []string{"b", "disk-sub"},
				},
				"C:/WinRepo/Src": {
					Files: []string{"Disk.ts"},
				},
				"c:/WinRepo/Src": {
					Files: []string{"Disk.ts"},
				},
			},
		}

		live := NewTypedOverlayVFS(base, maps.Clone(virtualFiles))
		snapshot := NewTypedOverlayVFS(base, virtualFiles).Snapshot()

		queries := []tspath.RootedDirectoryPath{
			"/",
			"/repo",
			"/repo/",
			"/repo/a",
			"/repo/a/",
			"/repo/a/b",
			"/repo/a/b/c",
			"/repo/a/b/c/deep.ts",
			"/repo/item",
			"/repo/trailing",
			"/repo/disk-only",
			"/repo/missing",
			"C:",
			"c:",
			"C:/",
			"c:/",
			"C:/WinRepo",
			"c:/WinRepo",
			"C:/WinRepo/",
			"c:/WinRepo/",
			"C:/WinRepo/Src",
			"c:/WinRepo/Src",
			`C:\WinRepo\Src`,
			`c:\WinRepo\Src\`,
			"C:/WinRepo/Nested",
			"c:/WinRepo/Nested/Sub",
			"c:/WinRepo/Disk",
			"C:/WinRepo/Missing",
			"//server",
			"//server/",
			"//server/share",
			"//server/share/",
			"//server/share/pkg",
			"file:///c:",
			"file:///c:/",
			"file:///c:/UrlRepo",
			"^/",
			"^/untitled",
		}
		assertOverlayParity(t, live, snapshot, queries)

		// Snapshot must isolate from later mutations to the caller map and
		// protect its internal slices from caller mutation of returned slices.
		delete(virtualFiles, "/repo/a/b/c/deep.ts")
		virtualFiles["/repo/later/added.ts"] = "later"
		if !snapshot.DirectoryExists("/repo/a/b/c") {
			t.Fatal("snapshot observed deletion in caller map")
		}
		if snapshot.DirectoryExists("/repo/later") {
			t.Fatal("snapshot observed insertion in caller map")
		}
		returned := snapshot.GetAccessibleEntries("/repo/a/b/c")
		returned.Files[0] = "mutated-by-caller"
		if got := snapshot.GetAccessibleEntries("/repo/a/b/c").Files; !slices.Equal(got, []string{"deep.ts"}) {
			t.Fatalf("caller mutation corrupted snapshot index: %v", got)
		}
	})

	t.Run("case-insensitive and large merged entries", func(t *testing.T) {
		t.Parallel()
		baseFiles := make([]string, 0, 24)
		for i := range 20 {
			baseFiles = append(baseFiles, fmt.Sprintf("disk-%02d.ts", i))
		}
		baseFiles = append(baseFiles, "A.js", "a.d.ts", "entry.ts", "zeta.ts")
		baseFilesCopy := append(slices.Clone(baseFiles), "file sentinel")
		baseDirsCopy := []string{"src", "lib", "dir sentinel"}

		virtualFiles := map[string]string{
			"/repo/Entry.ts":   "",
			"/repo/disk-00.ts": "",
			"/repo/disk-05.ts": "",
			"/repo/Src/a.ts":   "",
			"/repo/Lib/b.ts":   "",
		}
		for i := range 12 {
			virtualFiles[fmt.Sprintf("/repo/virtual-%02d.ts", i)] = ""
			virtualFiles[fmt.Sprintf("/repo/virtual-dir-%02d/x.ts", i)] = ""
		}

		for _, cs := range []tspath.CaseSensitivity{tspath.CaseSensitive, tspath.CaseInsensitive} {
			base := &stubOverlayBaseFS{
				sensitivity: cs,
				entries: map[string]vfs.Entries{
					"/repo": {
						Files:       baseFilesCopy[:len(baseFiles)],
						Directories: baseDirsCopy[:2],
					},
					"/repo/all-existing": {
						Files: []string{"one.ts", "two.ts"},
					},
				},
			}
			vf := maps.Clone(virtualFiles)
			vf["/repo/all-existing/one.ts"] = "edited"
			vf["/repo/all-existing/two.ts"] = "edited"

			live := NewTypedOverlayVFS(base, maps.Clone(vf))
			snapshot := NewTypedOverlayVFS(base, vf).Snapshot()

			assertOverlayParity(t, live, snapshot, []tspath.RootedDirectoryPath{
				"/",
				"/repo",
				"/Repo",
				"/repo/Src",
				"/repo/src",
				"/repo/all-existing",
				"/repo/virtual-dir-05",
			})
			if baseFilesCopy[len(baseFiles)] != "file sentinel" || baseDirsCopy[2] != "dir sentinel" {
				t.Fatalf("caseSensitivity=%v: snapshot mutated base slices", cs)
			}
		}
	})

	t.Run("empty virtual files skip Realpath and delegate", func(t *testing.T) {
		t.Parallel()
		for _, empty := range []map[string]string{nil, {}} {
			base := &stubOverlayBaseFS{
				sensitivity: tspath.CaseSensitive,
				dirs:        map[string]bool{"/repo": true},
				entries: map[string]vfs.Entries{
					"/repo": {Files: []string{"disk.ts"}, Directories: []string{"sub"}},
				},
				files: map[string]string{"/repo/disk.ts": "export const x = 1;"},
			}
			snapshot := NewTypedOverlayVFS(base, empty).Snapshot()
			if !snapshot.DirectoryExists("/repo") || snapshot.DirectoryExists("/missing") {
				t.Fatal("empty snapshot DirectoryExists mismatch")
			}
			entries := snapshot.GetAccessibleEntries("/repo")
			if !slices.Equal(entries.Files, []string{"disk.ts"}) || !slices.Equal(entries.Directories, []string{"sub"}) {
				t.Fatalf("empty snapshot GetAccessibleEntries = %+v", entries)
			}
			if text, ok := snapshot.ReadFile("/repo/disk.ts"); !ok || text != "export const x = 1;" {
				t.Fatalf("empty snapshot ReadFile = (%q, %v)", text, ok)
			}
			if base.realpathN != 0 {
				t.Fatalf("empty snapshot called Realpath %d times, want 0", base.realpathN)
			}
		}
	})

	t.Run("symlinks parity", func(t *testing.T) {
		t.Parallel()
		dir := tspath.NormalizePath(t.TempDir())
		realDir := filepath.Join(dir, "real")
		if err := os.MkdirAll(realDir, 0o755); err != nil {
			t.Fatal(err)
		}
		realFile := tspath.NormalizePath(filepath.Join(realDir, "target.ts"))
		if err := os.WriteFile(realFile, []byte("export const disk = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		linkFile := tspath.NormalizePath(filepath.Join(dir, "link.ts"))
		if err := os.Symlink(realFile, linkFile); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		linkDir := tspath.NormalizePath(filepath.Join(dir, "link-dir"))
		if err := os.Symlink(realDir, linkDir); err != nil {
			t.Skipf("dir symlink unavailable: %v", err)
		}

		canonicalReal := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(realFile)).AsString())
		virtualFiles := map[string]string{
			canonicalReal: "export const virtual = 2;\n",
			tspath.ResolvePath(dir, "virtual-sub/a.ts"): "export const sub = 3;\n",
		}
		live := NewTypedOverlayVFS(osvfs.FS(), maps.Clone(virtualFiles))
		snapshot := NewTypedOverlayVFS(osvfs.FS(), virtualFiles).Snapshot()

		queries := []tspath.RootedDirectoryPath{
			tspath.RootedDirectoryPathFromAbsolute(dir),
			tspath.RootedDirectoryPathFromAbsolute(tspath.NormalizePath(realDir)),
			tspath.RootedDirectoryPathFromAbsolute(linkDir),
			tspath.RootedDirectoryPathFromAbsolute(tspath.ResolvePath(dir, "virtual-sub")),
		}
		assertOverlayParity(t, live, snapshot, queries)

		for _, filePath := range []string{realFile, linkFile, tspath.ResolvePath(linkDir, "target.ts")} {
			rooted := tspath.RootedFilePathFromAbsolute(filePath)
			wantText, wantOK := live.ReadFile(rooted)
			gotText, gotOK := snapshot.ReadFile(rooted)
			if gotOK != wantOK || gotText != wantText {
				t.Errorf("ReadFile(%q): snapshot=(%q, %v), live=(%q, %v)", filePath, gotText, gotOK, wantText, wantOK)
			}
			if snapshot.HasVirtualFile(filePath) != live.HasVirtualFile(filePath) {
				t.Errorf("HasVirtualFile(%q) mismatch", filePath)
			}
		}
	})

	t.Run("encoded dynamic URI paths and config globbing", func(t *testing.T) {
		t.Parallel()
		const (
			file   = "^/~ts-uri~/custom/ts-nul-authority/src/app.ts"
			config = "^/tsconfig.json"
		)
		virtualFiles := map[string]string{
			file:   "export const value = 1;",
			config: `{"include":["**/*.ts"]}`,
		}
		base := &stubOverlayBaseFS{sensitivity: tspath.CaseSensitive}
		live := NewTypedOverlayVFS(base, maps.Clone(virtualFiles))
		snapshot := NewTypedOverlayVFS(base, virtualFiles).Snapshot()

		queries := []tspath.RootedDirectoryPath{
			tspath.RootedDirectoryPathFromAbsolute("^/"),
			tspath.RootedDirectoryPathFromAbsolute("^/~ts-uri~"),
			tspath.RootedDirectoryPathFromAbsolute("^/~ts-uri~/"),
			tspath.RootedDirectoryPathFromAbsolute("^/~ts-uri~/custom"),
			tspath.RootedDirectoryPathFromAbsolute("^/~ts-uri~/custom/"),
			tspath.RootedDirectoryPathFromAbsolute("^/~ts-uri~/custom/ts-nul-authority"),
			tspath.RootedDirectoryPathFromAbsolute("^/~ts-uri~/custom/ts-nul-authority/"),
			tspath.RootedDirectoryPathFromAbsolute("^/~ts-uri~/custom/ts-nul-authority/src"),
			tspath.RootedDirectoryPathFromAbsolute("^/~ts-uri~/custom/ts-nul-authority/src/"),
			tspath.RootedDirectoryPathFromAbsolute("^/~ts-uri~/other"),
			tspath.RootedDirectoryPathFromAbsolute("^/~ts-uri~/custom/other"),
		}
		assertOverlayParity(t, live, snapshot, queries)

		customDir := tspath.RootedDirectoryPathFromAbsolute("^/~ts-uri~/custom")
		customDirSlash := tspath.RootedDirectoryPathFromAbsolute("^/~ts-uri~/custom/")
		if gotKey, wantKey := overlayQueryDirKey(customDir), overlayQueryDirKey(customDirSlash); gotKey != wantKey {
			t.Errorf("overlayQueryDirKey(%q) = %q, want %q", customDir, gotKey, wantKey)
		}
		if !snapshot.DirectoryExists(customDir) {
			t.Errorf("snapshot.DirectoryExists(%q) = false, want true", customDir)
		}
		if gotDirs := snapshot.GetAccessibleEntries(customDir).Directories; !slices.Equal(gotDirs, []string{"ts-nul-authority"}) {
			t.Errorf("snapshot.GetAccessibleEntries(%q).Directories = %v, want [ts-nul-authority]", customDir, gotDirs)
		}

		parseConfigFiles := func(fs vfs.FS) []tspath.RootedFilePath {
			t.Helper()
			cfg, diagnostics := tsoptions.GetParsedCommandLineOfConfigFile(
				tspath.RootedFilePathFromAbsolute(config),
				&core.CompilerOptions{},
				nil,
				tsoptions.NewDefaultParseConfigHost(fs),
				nil,
			)
			if cfg == nil {
				t.Fatalf("failed to parse %s: %v", config, diagnostics)
			}
			return cfg.FileNames()
		}
		wantFiles := []tspath.RootedFilePath{tspath.RootedFilePathFromAbsolute(file)}
		liveFiles := parseConfigFiles(live)
		snapshotFiles := parseConfigFiles(snapshot)
		if !slices.Equal(liveFiles, wantFiles) {
			t.Errorf("live config files = %q, want %q", liveFiles, wantFiles)
		}
		if !slices.Equal(snapshotFiles, liveFiles) {
			t.Errorf("snapshot config files = %q, want %q", snapshotFiles, liveFiles)
		}
	})

	t.Run("concurrent snapshot queries", func(t *testing.T) {
		t.Parallel()
		snapshot := newTestOverlaySnapshot(200)
		var wg sync.WaitGroup
		for g := range 8 {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				for i := range 200 {
					pkg := (worker*13 + i) % 10
					dir := tspath.RootedDirectoryPath(fmt.Sprintf("/repo/packages/pkg-%03d/src", pkg))
					if !snapshot.DirectoryExists(dir) {
						t.Errorf("DirectoryExists(%q) = false, want true", dir)
						return
					}
					entries := snapshot.GetAccessibleEntries(dir)
					if len(entries.Files) != 21 {
						t.Errorf("GetAccessibleEntries(%q) file count = %d, want 21", dir, len(entries.Files))
						return
					}
				}
			}(g)
		}
		wg.Wait()
	})
}

func newTestOverlaySnapshot(fileCount int) *OverlayVFS {
	virtualFiles := make(map[string]string, fileCount)
	for i := range fileCount {
		pkg := i / 20
		file := i % 20
		key := fmt.Sprintf("/repo/packages/pkg-%03d/src/file-%02d.ts", pkg, file)
		virtualFiles[key] = "export const v = 1;\n"
	}
	base := &sharedDirectoryEntriesFS{
		sensitivity: tspath.CaseSensitive,
		dirExists: map[string]bool{
			"/repo/node_modules/react": true,
		},
		entries: vfs.Entries{
			Files:       []string{"file-00.ts", "file-01.ts", "index.ts"},
			Directories: []string{"nested"},
		},
	}
	return NewTypedOverlayVFS(base, virtualFiles).Snapshot()
}

type embeddedOverlaySnapshotFS struct {
	*OverlayVFS
}

func (f *embeddedOverlaySnapshotFS) SourceSnapshotFS() vfs.FS { return f.OverlayVFS }

type emptyOverrideFS struct {
	vfs.FS
	emptyDir string
}

func (f *emptyOverrideFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	if tspath.NormalizePath(path.AsString()) == f.emptyDir {
		return vfs.Entries{}
	}
	return f.FS.GetAccessibleEntries(path)
}

type completenessForwardingFS struct {
	vfs.FS
	realpathOverride map[string]string
}

func (f *completenessForwardingFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	if override, ok := f.realpathOverride[tspath.NormalizePath(path.AsString())]; ok {
		return tspath.RootedPathFromAbsolute(override)
	}
	return f.FS.Realpath(path)
}

func (f *completenessForwardingFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) AccessibleDirectoryEntries {
	return GetAccessibleEntriesWithCompleteness(f.FS, path)
}

type transitioningDirectoryEntriesFS struct {
	vfs.FS
	dir          string
	restore      bool
	reads        atomic.Int64
	laterEntries vfs.Entries
	dirExists    bool
}

func (f *transitioningDirectoryEntriesFS) CaseSensitivity() tspath.CaseSensitivity {
	return tspath.CaseSensitive
}

func (f *transitioningDirectoryEntriesFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	return tspath.NormalizePath(path.AsString()) == f.dir && f.dirExists
}

func (f *transitioningDirectoryEntriesFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	if tspath.NormalizePath(path.AsString()) != f.dir {
		return vfs.Entries{}
	}
	read := f.reads.Add(1)
	if f.restore && read > 1 {
		return f.laterEntries
	}
	return vfs.Entries{}
}

func TestVFSGetAccessibleEntriesWithCompleteness(t *testing.T) {
	t.Parallel()

	t.Run("overlay over existing empty or unreadable base directory is incomplete", func(t *testing.T) {
		t.Parallel()
		base := &sharedDirectoryEntriesFS{
			dirExists: map[string]bool{"/repo/pkg": true},
		}
		overlay := NewTypedOverlayVFS(base, map[string]string{
			"/repo/pkg/virtual.ts":    "export {};",
			"/repo/pkg/sub/nested.ts": "export {};",
			"/repo/virtual-only/a.ts": "export {};",
		})

		got := VFSGetAccessibleEntriesWithCompleteness(overlay, "/repo/pkg")
		if got.Complete || got.IsComplete() {
			t.Fatalf("existing base dir with empty base listing must be incomplete: %+v", got)
		}
		if !slices.Equal(got.Files, []string{"virtual.ts"}) || !slices.Equal(got.Directories, []string{"sub"}) {
			t.Fatalf("overlay entries = %+v", got.Entries)
		}

		// Snapshot preserves the same completeness semantics.
		snap := overlay.Snapshot()
		if gotSnap := VFSGetAccessibleEntriesWithCompleteness(snap, "/repo/pkg"); gotSnap.Complete || gotSnap.IsComplete() {
			t.Fatalf("snapshot over existing empty base dir must be incomplete: %+v", gotSnap)
		}

		// Purely virtual directory absent from base FS is complete.
		virtualOnly := VFSGetAccessibleEntriesWithCompleteness(overlay, "/repo/virtual-only")
		if !virtualOnly.Complete || !virtualOnly.IsComplete() {
			t.Fatalf("purely virtual dir must be complete: %+v", virtualOnly)
		}
		if !slices.Equal(virtualOnly.Files, []string{"a.ts"}) {
			t.Fatalf("virtual-only entries = %+v", virtualOnly.Entries)
		}
		if gotSnapVirtual := VFSGetAccessibleEntriesWithCompleteness(snap, "/repo/virtual-only"); !gotSnapVirtual.Complete || !gotSnapVirtual.IsComplete() {
			t.Fatalf("snapshot over purely virtual dir must be complete: %+v", gotSnapVirtual)
		}

		embedded := &embeddedOverlaySnapshotFS{OverlayVFS: overlay}
		if gotEmbedded := VFSGetAccessibleEntriesWithCompleteness(embedded, "/repo/pkg"); gotEmbedded.IsComplete() {
			t.Fatalf("embedded overlay wrapper over existing empty base dir must be incomplete: %+v", gotEmbedded)
		}
	})

	t.Run("overlay over readable non-empty base directory is complete", func(t *testing.T) {
		t.Parallel()
		base := &sharedDirectoryEntriesFS{
			entries:   vfs.Entries{Files: []string{"disk.ts"}},
			dirExists: map[string]bool{"/repo/pkg": true},
		}
		overlay := NewTypedOverlayVFS(base, map[string]string{
			"/repo/pkg/virtual.ts": "export {};",
		})
		for _, candidate := range []vfs.FS{overlay, overlay.Snapshot()} {
			got := VFSGetAccessibleEntriesWithCompleteness(candidate, "/repo/pkg")
			if !got.IsComplete() || !slices.Equal(got.Files, []string{"disk.ts", "virtual.ts"}) {
				t.Fatalf("%T readable base + overlay = %+v", candidate, got)
			}
		}

		// Overwriting the only disk file stays complete.
		overwrite := NewTypedOverlayVFS(base, map[string]string{
			"/repo/pkg/disk.ts": "edited",
		})
		for _, candidate := range []vfs.FS{overwrite, overwrite.Snapshot()} {
			if gotOverwrite := VFSGetAccessibleEntriesWithCompleteness(candidate, "/repo/pkg"); !gotOverwrite.IsComplete() {
				t.Fatalf("%T overwriting readable base file must stay complete: %+v", candidate, gotOverwrite)
			}
		}
	})

	t.Run("nested overlays preserve incompleteness from unreadable base", func(t *testing.T) {
		t.Parallel()
		base := &sharedDirectoryEntriesFS{
			dirExists: map[string]bool{"/repo/pkg": true},
		}
		inner := NewTypedOverlayVFS(base, map[string]string{"/repo/pkg/a.ts": ""})
		outer := NewTypedOverlayVFS(inner, map[string]string{"/repo/pkg/b.ts": ""})
		for _, candidate := range []vfs.FS{outer, outer.Snapshot()} {
			got := VFSGetAccessibleEntriesWithCompleteness(candidate, "/repo/pkg")
			if got.IsComplete() {
				t.Fatalf("%T nested overlay over existing empty base must be incomplete: %+v", candidate, got)
			}
			if !slices.Equal(got.Files, []string{"a.ts", "b.ts"}) {
				t.Fatalf("%T nested overlay files = %v", candidate, got.Files)
			}
		}

		// Purely virtual nested overlays stay complete.
		virtualInner := NewTypedOverlayVFS(base, map[string]string{"/repo/virtual/a.ts": ""})
		virtualOuter := NewTypedOverlayVFS(virtualInner, map[string]string{"/repo/virtual/b.ts": ""})
		for _, candidate := range []vfs.FS{virtualOuter, virtualOuter.Snapshot()} {
			got := VFSGetAccessibleEntriesWithCompleteness(candidate, "/repo/virtual")
			if !got.IsComplete() {
				t.Fatalf("%T nested purely virtual overlay must be complete: %+v", candidate, got)
			}
		}
	})

	t.Run("custom GetAccessibleEntries override is never bypassed", func(t *testing.T) {
		t.Parallel()
		base := &sharedDirectoryEntriesFS{
			entries:   vfs.Entries{Files: []string{"disk.ts"}},
			dirExists: map[string]bool{"/repo/pkg": true},
		}
		overlay := NewOverlayVFS(base, map[string]string{"/repo/pkg/virtual.ts": ""})
		wrapped := &emptyOverrideFS{FS: overlay, emptyDir: "/repo/pkg"}
		got := VFSGetAccessibleEntriesWithCompleteness(wrapped, "/repo/pkg")
		if got.IsComplete() || len(got.Files) != 0 || len(got.Directories) != 0 {
			t.Fatalf("emptyOverrideFS must not be bypassed: %+v", got)
		}
	})

	t.Run("AccessibleDirectoryEntriesFS wrapper forwards completeness and preserves Realpath", func(t *testing.T) {
		t.Parallel()
		base := &sharedDirectoryEntriesFS{
			dirExists: map[string]bool{"/repo/pkg": true},
		}
		for _, overlay := range []*OverlayVFS{
			NewTypedOverlayVFS(base, map[string]string{
				"/repo/pkg/virtual.ts":    "export {};",
				"/repo/virtual-only/a.ts": "export {};",
			}),
			NewTypedOverlayVFS(base, map[string]string{
				"/repo/pkg/virtual.ts":    "export {};",
				"/repo/virtual-only/a.ts": "export {};",
			}).Snapshot(),
		} {
			forwarded := &completenessForwardingFS{
				FS: overlay,
				realpathOverride: map[string]string{
					"/repo/pkg/virtual.ts": "/canonical/pkg/virtual.ts",
				},
			}
			if got := forwarded.Realpath("/repo/pkg/virtual.ts").AsString(); got != "/canonical/pkg/virtual.ts" {
				t.Fatalf("Realpath override lost: got %q", got)
			}
			outer := NewTypedOverlayVFS(forwarded, map[string]string{
				"/repo/pkg/outer.ts":      "export {};",
				"/repo/virtual-only/b.ts": "export {};",
			})
			for _, candidate := range []vfs.FS{
				forwarded,
				outer,
				outer.Snapshot(),
			} {
				if got := VFSGetAccessibleEntriesWithCompleteness(candidate, "/repo/pkg"); got.IsComplete() {
					t.Fatalf("%T over existing empty base dir must be incomplete: %+v", candidate, got)
				}
				if got := VFSGetAccessibleEntriesWithCompleteness(candidate, "/repo/virtual-only"); !got.IsComplete() {
					t.Fatalf("%T over purely virtual dir must be complete: %+v", candidate, got)
				}
			}
		}

		readableBase := &sharedDirectoryEntriesFS{
			entries:   vfs.Entries{Files: []string{"disk.ts"}},
			dirExists: map[string]bool{"/repo/pkg": true},
		}
		readableOverlay := NewTypedOverlayVFS(readableBase, map[string]string{
			"/repo/pkg/virtual.ts": "export {};",
		})
		forwardedReadable := &completenessForwardingFS{FS: readableOverlay}
		got := VFSGetAccessibleEntriesWithCompleteness(forwardedReadable, "/repo/pkg")
		if !got.IsComplete() || !slices.Equal(got.Files, []string{"disk.ts", "virtual.ts"}) {
			t.Fatalf("%T over readable base + overlay = %+v", forwardedReadable, got)
		}
	})

	t.Run("DirectoryEntriesComplete never re-reads overlay or AccessibleDirectoryEntriesFS", func(t *testing.T) {
		t.Parallel()
		for _, indexed := range []bool{false, true} {
			base := &transitioningDirectoryEntriesFS{
				dir:          "/repo/pkg",
				restore:      true,
				laterEntries: vfs.Entries{Files: []string{"disk.ts", ".gitignore"}},
				dirExists:    true,
			}
			overlay := NewTypedOverlayVFS(base, map[string]string{
				"/repo/pkg/virtual.ts": "export {};",
			})
			if indexed {
				overlay = overlay.Snapshot()
			}
			got := VFSGetAccessibleEntriesWithCompleteness(overlay, "/repo/pkg")
			if got.Complete || got.IsComplete() {
				t.Fatalf("indexed=%v: first observation must be incomplete: %+v", indexed, got)
			}
			rootedDir := tspath.RootedDirectoryPathFromAbsolute("/repo/pkg")
			if DirectoryEntriesComplete(overlay, rootedDir, got.Entries) {
				t.Fatalf("indexed=%v: DirectoryEntriesComplete must not re-read overlay base", indexed)
			}
			if DirectoryEntriesComplete(&completenessForwardingFS{FS: overlay}, rootedDir, got.Entries) {
				t.Fatalf("indexed=%v: DirectoryEntriesComplete must not re-read AccessibleDirectoryEntriesFS", indexed)
			}
			if reads := base.reads.Load(); reads != 1 {
				t.Fatalf("indexed=%v: DirectoryEntriesComplete caused extra base reads: %d, want 1", indexed, reads)
			}
		}
	})

	t.Run("DirectoryEntriesCompletenessProvider and SupportsCachedDirectoryEntries edge cases", func(t *testing.T) {
		t.Parallel()
		var nilOverlay *OverlayVFS
		rootedDir := tspath.RootedDirectoryPathFromAbsolute("/repo/pkg")
		sampleEntries := vfs.Entries{Files: []string{"a.ts"}}

		if DirectoryEntriesComplete(nil, rootedDir, sampleEntries) {
			t.Fatal("untyped nil FS must report incomplete")
		}
		if mayHavePartialDirectoryEntries(nil, rootedDir) {
			t.Fatal("untyped nil FS must report non-partial")
		}
		if DirectoryEntriesComplete(nilOverlay, rootedDir, sampleEntries) {
			t.Fatal("typed-nil *OverlayVFS must report incomplete")
		}
		if mayHavePartialDirectoryEntries(nilOverlay, rootedDir) {
			t.Fatal("typed-nil *OverlayVFS must report non-partial")
		}

		// Direct completeness (delegate == false) reports complete and non-partial.
		direct := &completenessProviderTestFS{FS: osvfs.FS(), delegate: false}
		if !DirectoryEntriesComplete(direct, rootedDir, sampleEntries) {
			t.Fatal("non-delegating DirectoryEntriesCompletenessProvider must report complete")
		}
		if mayHavePartialDirectoryEntries(direct, rootedDir) {
			t.Fatal("non-delegating DirectoryEntriesCompletenessProvider must report non-partial")
		}

		// Self-cyclic, 2-hop cyclic, dynamically non-comparable, and deep provider
		// chains fail conservatively without panicking or looping.
		selfProvider := &completenessProviderTestFS{FS: osvfs.FS(), delegate: true}
		selfProvider.next = selfProvider
		if DirectoryEntriesComplete(selfProvider, rootedDir, sampleEntries) {
			t.Fatal("self-cyclic DirectoryEntriesCompletenessProvider must report incomplete")
		}
		if !mayHavePartialDirectoryEntries(selfProvider, rootedDir) {
			t.Fatal("self-cyclic DirectoryEntriesCompletenessProvider must conservatively report mayHavePartial")
		}

		cycleProviderA := &completenessProviderTestFS{FS: osvfs.FS(), delegate: true}
		cycleProviderB := &completenessProviderTestFS{FS: osvfs.FS(), next: cycleProviderA, delegate: true}
		cycleProviderA.next = cycleProviderB
		if DirectoryEntriesComplete(cycleProviderA, rootedDir, sampleEntries) {
			t.Fatal("2-hop cyclic DirectoryEntriesCompletenessProvider must report incomplete")
		}
		if !mayHavePartialDirectoryEntries(cycleProviderA, rootedDir) {
			t.Fatal("2-hop cyclic DirectoryEntriesCompletenessProvider must conservatively report mayHavePartial")
		}

		nonCompProvider := nonComparableCompletenessProviderTestFS{
			FS:   osvfs.FS(),
			tags: []string{"non-comparable"},
		}
		if !DirectoryEntriesComplete(nonCompProvider, rootedDir, sampleEntries) {
			t.Fatal("non-comparable DirectoryEntriesCompletenessProvider delegating to osvfs must report complete")
		}
		if mayHavePartialDirectoryEntries(nonCompProvider, rootedDir) {
			t.Fatal("non-comparable DirectoryEntriesCompletenessProvider delegating to osvfs must report non-partial")
		}

		// SourceSnapshotIdentity terminates safely on self-returning and deep chains.
		selfSnap := &selfReturningSnapshotFS{FS: osvfs.FS()}
		if got := SourceSnapshotIdentity(selfSnap); got != selfSnap {
			t.Fatalf("SourceSnapshotIdentity(selfSnap) = %T, want selfSnap", got)
		}
		deepSnap := osvfs.FS()
		for range MaxOverlayUnwrapDepth {
			deepSnap = &snapshotProviderFS{FS: osvfs.FS(), inner: deepSnap}
		}
		if got := SourceSnapshotIdentity(deepSnap); got != nil {
			t.Fatalf("SourceSnapshotIdentity(deepSnap) = %T, want nil beyond MaxOverlayUnwrapDepth", got)
		}

		deepProvider := osvfs.FS()
		for range MaxOverlayUnwrapDepth {
			deepProvider = &completenessProviderTestFS{FS: osvfs.FS(), next: deepProvider, delegate: true}
		}
		if DirectoryEntriesComplete(deepProvider, rootedDir, sampleEntries) {
			t.Fatal("deep DirectoryEntriesCompletenessProvider chain beyond MaxOverlayUnwrapDepth must report incomplete")
		}
		if !mayHavePartialDirectoryEntries(deepProvider, rootedDir) {
			t.Fatal("deep DirectoryEntriesCompletenessProvider chain beyond MaxOverlayUnwrapDepth must report mayHavePartial")
		}

		// SupportsCachedDirectoryEntries unwraps forwarders, empty overlays, and snapshot views,
		// while rejecting non-empty overlays, uncached targets, typed-nils, and cycles.
		cachedLeaf := &cyclicCachedEntriesFS{FS: osvfs.FS()}
		if !SupportsCachedDirectoryEntries(cachedLeaf) {
			t.Fatal("CachedAccessibleDirectoryEntriesFS leaf must support cached directory entries")
		}
		if !SupportsCachedDirectoryEntries(&cachedForwarderTestFS{FS: osvfs.FS(), target: cachedLeaf}) {
			t.Fatal("forwarder over cached leaf must support cached directory entries")
		}
		if SupportsCachedDirectoryEntries(&cachedForwarderTestFS{FS: osvfs.FS(), target: osvfs.FS()}) {
			t.Fatal("forwarder over uncached FS must not report cached directory entries")
		}
		if !SupportsCachedDirectoryEntries(NewTypedOverlayVFS(cachedLeaf, nil)) {
			t.Fatal("empty OverlayVFS over cached leaf must support cached directory entries")
		}
		if SupportsCachedDirectoryEntries(NewTypedOverlayVFS(cachedLeaf, map[string]string{"/repo/a.ts": ""})) {
			t.Fatal("non-empty OverlayVFS must not support cached directory entries")
		}
		var nilForwarder *cachedForwarderTestFS
		if SupportsCachedDirectoryEntries(nilForwarder) {
			t.Fatal("typed-nil forwarder must return false")
		}
		selfForwarder := &cachedForwarderTestFS{FS: osvfs.FS()}
		selfForwarder.target = selfForwarder
		if SupportsCachedDirectoryEntries(selfForwarder) {
			t.Fatal("self-cyclic forwarder must return false")
		}

		// Non-pointer typed-nil SourceSnapshotFSProvider must return nil from
		// SourceSnapshotIdentity without panicking or invoking SourceSnapshotFS.
		var nilSliceFS sliceSnapshotTestFS
		if got := SourceSnapshotIdentity(nilSliceFS); got != nil {
			t.Fatalf("SourceSnapshotIdentity(nil slice) = %T, want nil", got)
		}
		if got := SourceSnapshotIdentity(&snapshotProviderFS{FS: osvfs.FS(), inner: nilSliceFS}); got != nil {
			t.Fatalf("SourceSnapshotIdentity(wrapper over nil slice) = %T, want nil", got)
		}

		// SourceSnapshotFSProvider and DirectoryEntriesCompletenessProvider returning
		// nil, typed-nil, or self fail closed for DirectoryEntriesComplete and
		// mayHavePartialDirectoryEntries.
		for _, tc := range []struct {
			name string
			fsys vfs.FS
		}{
			{"untyped nil inner", &snapshotProviderFS{FS: osvfs.FS(), inner: nil}},
			{"typed-nil pointer inner", &snapshotProviderFS{FS: osvfs.FS(), inner: nilOverlay}},
			{"typed-nil slice inner", &snapshotProviderFS{FS: osvfs.FS(), inner: nilSliceFS}},
			{"self-cyclic snapshot provider", selfSnap},
			{"completeness provider untyped nil next", &completenessProviderTestFS{FS: osvfs.FS(), next: nil, delegate: true}},
			{"completeness provider typed-nil pointer next", &completenessProviderTestFS{FS: osvfs.FS(), next: nilOverlay, delegate: true}},
			{"completeness provider typed-nil slice next", &completenessProviderTestFS{FS: osvfs.FS(), next: nilSliceFS, delegate: true}},
		} {
			if DirectoryEntriesComplete(tc.fsys, rootedDir, sampleEntries) {
				t.Fatalf("%s: DirectoryEntriesComplete = true, want false (fail closed)", tc.name)
			}
			if !mayHavePartialDirectoryEntries(tc.fsys, rootedDir) {
				t.Fatalf("%s: mayHavePartialDirectoryEntries = false, want true (fail closed)", tc.name)
			}
		}
	})
}

type sliceSnapshotTestFS []vfs.FS

var (
	_ vfs.FS                   = sliceSnapshotTestFS(nil)
	_ SourceSnapshotFSProvider = sliceSnapshotTestFS(nil)
)

func (s sliceSnapshotTestFS) SourceSnapshotFS() vfs.FS {
	panic("SourceSnapshotFS must not be called on typed-nil slice")
}
func (s sliceSnapshotTestFS) CaseSensitivity() tspath.CaseSensitivity         { return tspath.CaseSensitive }
func (s sliceSnapshotTestFS) FileExists(tspath.RootedFilePath) bool           { return false }
func (s sliceSnapshotTestFS) ReadFile(tspath.RootedFilePath) (string, bool)   { return "", false }
func (s sliceSnapshotTestFS) DirectoryExists(tspath.RootedDirectoryPath) bool { return false }
func (s sliceSnapshotTestFS) GetAccessibleEntries(tspath.RootedDirectoryPath) vfs.Entries {
	return vfs.Entries{}
}
func (s sliceSnapshotTestFS) Stat(tspath.RootedPath) vfs.FileInfo                       { return nil }
func (s sliceSnapshotTestFS) WalkDir(tspath.RootedDirectoryPath, vfs.WalkDirFunc) error { return nil }
func (s sliceSnapshotTestFS) Realpath(p tspath.RootedPath) tspath.RootedPath            { return p }
func (s sliceSnapshotTestFS) WriteFile(tspath.RootedFilePath, string) error             { return nil }
func (s sliceSnapshotTestFS) AppendFile(tspath.RootedFilePath, string) error            { return nil }
func (s sliceSnapshotTestFS) Remove(tspath.RootedPath) error                            { return nil }
func (s sliceSnapshotTestFS) Chtimes(tspath.RootedPath, time.Time, time.Time) error     { return nil }

type completenessProviderTestFS struct {
	vfs.FS
	next     vfs.FS
	delegate bool
}

var _ DirectoryEntriesCompletenessProvider = (*completenessProviderTestFS)(nil)

func (f *completenessProviderTestFS) DirectoryEntriesCompletenessBase(_ tspath.RootedDirectoryPath) (vfs.FS, bool) {
	return f.next, f.delegate
}

type nonComparableCompletenessProviderTestFS struct {
	vfs.FS
	tags []string
}

var _ DirectoryEntriesCompletenessProvider = nonComparableCompletenessProviderTestFS{}

func (f nonComparableCompletenessProviderTestFS) DirectoryEntriesCompletenessBase(_ tspath.RootedDirectoryPath) (vfs.FS, bool) {
	return f.FS, true
}

type cachedForwarderTestFS struct {
	vfs.FS
	target vfs.FS
}

var _ CachedDirectoryEntriesForwarder = (*cachedForwarderTestFS)(nil)

func (f *cachedForwarderTestFS) CachedAccessibleEntriesWithCompleteness(
	path tspath.RootedDirectoryPath,
	probe CachedDirectoryEntriesProbe,
) (AccessibleDirectoryEntries, bool) {
	if f == nil {
		return AccessibleDirectoryEntries{}, false
	}
	return probe.Lookup(f.target, path)
}

func (f *cachedForwarderTestFS) CachedDirectoryEntriesTarget() vfs.FS {
	if f == nil {
		return nil
	}
	return f.target
}

type baseOnlyFS struct {
	vfs.FS
	base vfs.FS
}

func (f *baseOnlyFS) BaseFS() vfs.FS { return f.base }

type snapshotProviderFS struct {
	vfs.FS
	inner vfs.FS
}

func (f *snapshotProviderFS) SourceSnapshotFS() vfs.FS { return f.inner }

type customManifestCheckFS struct {
	vfs.FS
	inner vfs.FS
}

var _ OverlayProbeFS = (*customManifestCheckFS)(nil)

func (f *customManifestCheckFS) ProbeOverlay(probe OverlayProbe) bool {
	return probe.Has(f.inner)
}

type branchingManifestCheckFS struct {
	vfs.FS
	left  vfs.FS
	right vfs.FS
}

var _ OverlayProbeFS = (*branchingManifestCheckFS)(nil)

func (f *branchingManifestCheckFS) ProbeOverlay(probe OverlayProbe) bool {
	return probe.Has(f.left) || probe.Has(f.right)
}

type selfReturningSnapshotFS struct {
	vfs.FS
}

func (f *selfReturningSnapshotFS) SourceSnapshotFS() vfs.FS { return f }

type selfReturningBaseFS struct {
	vfs.FS
}

func (f *selfReturningBaseFS) BaseFS() vfs.FS { return f }

type nonComparableSelfBaseFS struct {
	vfs.FS
	tags []string
}

func (f nonComparableSelfBaseFS) BaseFS() vfs.FS { return f }

// interfaceWrappingBaseFS is statically comparable (its fields are interfaces),
// but dynamically non-comparable when FS holds nonComparableSelfBaseFS.
type interfaceWrappingBaseFS struct {
	vfs.FS
}

func (f interfaceWrappingBaseFS) BaseFS() vfs.FS { return f }

type embeddedOverlayWithoutSnapshotFS struct {
	*OverlayVFS
}

func TestHasOverlayPackageJSON(t *testing.T) {
	t.Parallel()

	t.Run("nil and plain filesystems", func(t *testing.T) {
		t.Parallel()
		var nilOverlay *OverlayVFS
		for _, candidate := range []vfs.FS{
			nil,
			nilOverlay,
			osvfs.FS(),
			&embeddedOverlayWithoutSnapshotFS{},
		} {
			if HasOverlayPackageJSON(candidate) {
				t.Fatalf("HasOverlayPackageJSON(%T) = true, want false", candidate)
			}
		}
	})

	t.Run("matches package.json case-insensitively across wrappers", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name  string
			files map[string]string
			want  bool
		}{
			{name: "empty", files: map[string]string{}, want: false},
			{name: "source_only", files: map[string]string{"/repo/src/a.ts": "export {};"}, want: false},
			{name: "prefix_mismatch", files: map[string]string{"/repo/my-package.json": "{}"}, want: false},
			{name: "directory_named_package_json", files: map[string]string{"/repo/package.json/index.ts": "export {};"}, want: false},
			{name: "lowercase", files: map[string]string{"/repo/src/pkg/package.json": "{}"}, want: true},
			{name: "mixed_case", files: map[string]string{"/repo/src/Pkg/Package.JSON": "{}"}, want: true},
			{name: "windows_separator", files: map[string]string{`C:\repo\Pkg\PACKAGE.JSON`: "{}"}, want: true},
			{name: "bare_name", files: map[string]string{"package.json": "{}"}, want: true},
		}

		for _, tc := range cases {
			for _, indexed := range []bool{false, true} {
				overlay := NewTypedOverlayVFS(osvfs.FS(), tc.files)
				if indexed {
					overlay = overlay.Snapshot()
				}
				candidates := []struct {
					label string
					fs    vfs.FS
				}{
					{"overlay", overlay},
					{"embedded_overlay", &embeddedOverlayWithoutSnapshotFS{OverlayVFS: overlay}},
					{"snapshot_provider", &snapshotProviderFS{FS: osvfs.FS(), inner: overlay}},
					{"base_provider", &baseOnlyFS{FS: osvfs.FS(), base: overlay}},
					{"custom_checker", &customManifestCheckFS{FS: osvfs.FS(), inner: overlay}},
				}
				for _, candidate := range candidates {
					if got := HasOverlayPackageJSON(candidate.fs); got != tc.want {
						t.Fatalf("%s indexed=%v %s: HasOverlayPackageJSON = %v, want %v", tc.name, indexed, candidate.label, got, tc.want)
					}
				}
			}
		}
	})

	t.Run("nested overlay recurses into base", func(t *testing.T) {
		t.Parallel()
		inner := NewTypedOverlayVFS(osvfs.FS(), map[string]string{
			"/repo/src/Pkg/package.json": `{"name":"upper"}`,
		})
		outer := NewTypedOverlayVFS(inner, map[string]string{
			"/repo/src/a.ts": "export {};",
		})
		for _, candidate := range []vfs.FS{outer, outer.Snapshot()} {
			if !HasOverlayPackageJSON(candidate) {
				t.Fatalf("nested HasOverlayPackageJSON(%T) = false, want true", candidate)
			}
		}
	})

	t.Run("guards self-returning and cyclic wrappers without panicking", func(t *testing.T) {
		t.Parallel()
		cycleA := &baseOnlyFS{FS: osvfs.FS()}
		cycleB := &baseOnlyFS{FS: osvfs.FS(), base: cycleA}
		cycleA.base = cycleB

		selfManifest := &customManifestCheckFS{FS: osvfs.FS()}
		selfManifest.inner = selfManifest

		mixedBase := &baseOnlyFS{FS: osvfs.FS()}
		mixedManifest := &customManifestCheckFS{FS: osvfs.FS(), inner: mixedBase}
		mixedBase.base = mixedManifest

		branchCycle := &branchingManifestCheckFS{FS: osvfs.FS()}
		branchCycle.left = branchCycle
		branchCycle.right = branchCycle

		for _, candidate := range []vfs.FS{
			&selfReturningSnapshotFS{FS: osvfs.FS()},
			&selfReturningBaseFS{FS: osvfs.FS()},
			nonComparableSelfBaseFS{FS: osvfs.FS(), tags: []string{"non-comparable"}},
			interfaceWrappingBaseFS{FS: nonComparableSelfBaseFS{FS: osvfs.FS(), tags: []string{"non-comparable"}}},
			cycleA,
			selfManifest,
			mixedBase,
			branchCycle,
		} {
			if HasOverlayPackageJSON(candidate) {
				t.Fatalf("cyclic/self-returning HasOverlayPackageJSON(%T) = true, want false", candidate)
			}
		}

		// Depth bound applies across OverlayProbeFS hops as well.
		var deep vfs.FS = NewTypedOverlayVFS(osvfs.FS(), map[string]string{
			"/repo/package.json": "{}",
		})
		for range MaxOverlayUnwrapDepth {
			deep = &customManifestCheckFS{FS: osvfs.FS(), inner: deep}
		}
		if HasOverlayPackageJSON(deep) {
			t.Fatal("deep OverlayProbeFS chain beyond maxOverlayUnwrapDepth must stop and return false")
		}
	})

	t.Run("deduplicates shared DAG wrappers without exhausting step bound", func(t *testing.T) {
		t.Parallel()
		pkgOverlay := NewTypedOverlayVFS(osvfs.FS(), map[string]string{
			"/repo/package.json": "{}",
		})
		shared := osvfs.FS()
		for range 10 {
			shared = &branchingManifestCheckFS{FS: osvfs.FS(), left: shared, right: shared}
		}
		outer := &branchingManifestCheckFS{FS: osvfs.FS(), left: shared, right: pkgOverlay}
		if !HasOverlayPackageJSON(outer) {
			t.Fatal("shared branching DAG must deduplicate visited wrappers and still reach outer right branch")
		}

		asymmetric := osvfs.FS()
		for range 10 {
			asymmetric = &branchingManifestCheckFS{
				FS:    osvfs.FS(),
				left:  &customManifestCheckFS{FS: osvfs.FS(), inner: asymmetric},
				right: asymmetric,
			}
		}
		outerAsymmetric := &branchingManifestCheckFS{FS: osvfs.FS(), left: asymmetric, right: pkgOverlay}
		if !HasOverlayPackageJSON(outerAsymmetric) {
			t.Fatal("asymmetric branching DAG must deduplicate visited wrappers and still reach outer right branch")
		}
	})

	t.Run("revisits depth-cut shared wrapper on shorter path in both orders", func(t *testing.T) {
		t.Parallel()
		pkgOverlay := NewTypedOverlayVFS(osvfs.FS(), map[string]string{
			"/repo/package.json": "{}",
		})
		var sharedWrapper vfs.FS = &customManifestCheckFS{FS: osvfs.FS(), inner: pkgOverlay}

		// From the root branching node (depth 0):
		// - longPath reaches sharedWrapper at depth 31 (so pkgOverlay hits depth 32 cutoff).
		// - shortPath reaches sharedWrapper at depth 3 (so pkgOverlay is at depth 4).
		longPath := sharedWrapper
		for range MaxOverlayUnwrapDepth - 2 {
			longPath = &customManifestCheckFS{FS: osvfs.FS(), inner: longPath}
		}
		shortPath := sharedWrapper
		for range 2 {
			shortPath = &customManifestCheckFS{FS: osvfs.FS(), inner: shortPath}
		}

		// Sanity check: the 32-hop path alone is cut off by maxOverlayUnwrapDepth.
		if HasOverlayPackageJSON(&customManifestCheckFS{FS: osvfs.FS(), inner: longPath}) {
			t.Fatal("32-hop path alone must hit maxOverlayUnwrapDepth cutoff")
		}

		longFirst := &branchingManifestCheckFS{FS: osvfs.FS(), left: longPath, right: shortPath}
		if !HasOverlayPackageJSON(longFirst) {
			t.Fatal("long-path-first must revisit shared wrapper when reached on shorter path")
		}

		shortFirst := &branchingManifestCheckFS{FS: osvfs.FS(), left: shortPath, right: longPath}
		if !HasOverlayPackageJSON(shortFirst) {
			t.Fatal("short-path-first must find virtual package.json on shared wrapper")
		}
	})
}

type cyclicCachedEntriesFS struct {
	vfs.FS
	next vfs.FS
}

var _ CachedAccessibleDirectoryEntriesFS = (*cyclicCachedEntriesFS)(nil)

func (f *cyclicCachedEntriesFS) CachedAccessibleEntriesWithCompleteness(
	path tspath.RootedDirectoryPath,
	probe CachedDirectoryEntriesProbe,
) (AccessibleDirectoryEntries, bool) {
	return probe.Lookup(f.next, path)
}

func TestHasVirtualOverlayEntries(t *testing.T) {
	t.Parallel()

	t.Run("nil, plain, and empty overlays return false", func(t *testing.T) {
		t.Parallel()
		var nilOverlay *OverlayVFS
		emptyOverlay := NewTypedOverlayVFS(osvfs.FS(), nil)
		for _, candidate := range []vfs.FS{
			nil,
			nilOverlay,
			osvfs.FS(),
			emptyOverlay,
			emptyOverlay.Snapshot(),
			&customManifestCheckFS{FS: osvfs.FS(), inner: emptyOverlay},
		} {
			if HasVirtualOverlayEntries(candidate) {
				t.Fatalf("HasVirtualOverlayEntries(%T) = true, want false", candidate)
			}
		}
	})

	t.Run("detects non-package virtual files across wrappers and DAGs", func(t *testing.T) {
		t.Parallel()
		plainOverlay := NewTypedOverlayVFS(osvfs.FS(), map[string]string{
			"/repo/src/index.ts": "export {};",
		})
		for _, candidate := range []vfs.FS{
			plainOverlay,
			plainOverlay.Snapshot(),
			&customManifestCheckFS{FS: osvfs.FS(), inner: plainOverlay},
			&branchingManifestCheckFS{FS: osvfs.FS(), left: osvfs.FS(), right: plainOverlay},
			&embeddedOverlayWithoutSnapshotFS{OverlayVFS: plainOverlay},
		} {
			if !HasVirtualOverlayEntries(candidate) {
				t.Fatalf("HasVirtualOverlayEntries(%T) = false, want true", candidate)
			}
		}

		// Cycles and deep chains stay strictly bounded.
		selfCycle := &customManifestCheckFS{FS: osvfs.FS()}
		selfCycle.inner = selfCycle
		if HasVirtualOverlayEntries(selfCycle) {
			t.Fatal("self-cyclic OverlayProbeFS must return false")
		}

		var deep vfs.FS = plainOverlay
		for range MaxOverlayUnwrapDepth {
			deep = &customManifestCheckFS{FS: osvfs.FS(), inner: deep}
		}
		if HasVirtualOverlayEntries(deep) {
			t.Fatal("deep OverlayProbeFS chain beyond maxOverlayUnwrapDepth must return false")
		}

		// Shared DAG wrappers are deduplicated and revisit depth-cut nodes on shorter paths.
		shared := osvfs.FS()
		for range 10 {
			shared = &branchingManifestCheckFS{FS: osvfs.FS(), left: shared, right: shared}
		}
		if !HasVirtualOverlayEntries(&branchingManifestCheckFS{FS: osvfs.FS(), left: shared, right: plainOverlay}) {
			t.Fatal("shared DAG must still reach outer virtual overlay")
		}
	})

	t.Run("CachedAccessibleEntriesWithCompleteness terminates on cyclic wrappers", func(t *testing.T) {
		t.Parallel()
		cyclic := &cyclicCachedEntriesFS{FS: osvfs.FS()}
		cyclic.next = cyclic
		dir, ok := RootedDirectoryPath(tspath.NormalizePath(t.TempDir()))
		if !ok {
			t.Fatal("expected valid rooted temp dir")
		}
		if _, hit := CachedAccessibleEntriesWithCompleteness(cyclic, dir); hit {
			t.Fatal("cyclic CachedAccessibleDirectoryEntriesFS must return false")
		}
	})
}

func writeOverlayTestFile(t *testing.T, dir string, name string, contents []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, contents, 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return tspath.NormalizePath(path)
}

// TestSourceHasBOMFromOverlay locks in that caller-supplied content answers for
// itself. Consulting the file behind an overlay would report a mark on a buffer
// that does not have one, and miss a mark on one that does.
func TestSourceHasBOMFromOverlay(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	markedOnDisk := writeOverlayTestFile(t, dir, "marked.ts", []byte(sourcebom.BOM+"let a = 1;\n"))
	cleanOnDisk := writeOverlayTestFile(t, dir, "clean.ts", []byte("let a = 1;\n"))

	fs := NewOverlayVFS(osvfs.FS(), map[string]string{
		markedOnDisk: "let a = 1;\n",
		cleanOnDisk:  sourcebom.BOM + "let a = 1;\n",
	})

	if sourcebom.SourceHasBOM(fs, markedOnDisk) {
		t.Error("a clean overlay over a marked file reports a mark")
	}
	if !sourcebom.SourceHasBOM(fs, cleanOnDisk) {
		t.Error("a marked overlay over a clean file reports no mark")
	}

	// The text handed to the parser never carries the mark, whichever side it
	// came from, so offsets measured against it agree across both shapes.
	if text, _ := fs.ReadFile(tspath.RootedFilePathFromAbsolute(cleanOnDisk)); text != "let a = 1;\n" {
		t.Errorf("overlay ReadFile = %q, want the text without its mark", text)
	}
	if size := fs.Stat(tspath.RootedPathFromAbsolute(cleanOnDisk)).Size(); size != int64(len("let a = 1;\n")) {
		t.Errorf("overlay Stat size = %d, want the size without the mark", size)
	}

	t.Run("Windows realpath alias", func(t *testing.T) {
		t.Parallel()
		const alias = "C:/Link/source.ts"
		const canonical = "c:/Physical/source.ts"
		base := &stubOverlayBaseFS{
			FS:          osvfs.FS(),
			sensitivity: tspath.CaseSensitive,
			realPaths:   map[string]string{alias: "C:/Physical/source.ts"},
		}
		files := map[string]string{canonical: sourcebom.BOM + "let value = 1;"}
		overlay := NewOverlayVFS(base, files)
		if !sourcebom.SourceHasBOM(overlay, alias) {
			t.Fatal("realpath drive spelling lost the overlay BOM")
		}
		if text, ok := overlay.ReadFile(alias); !ok || text != "let value = 1;" {
			t.Fatalf("realpath drive spelling lost the overlay text: %q, %v", text, ok)
		}
		files[canonical] = "let value = 20;"
		info := overlay.Stat(alias)
		if sourcebom.SourceHasBOM(overlay, alias) || info == nil || info.Size() != int64(len(files[canonical])) {
			t.Fatal("BOM and Stat did not observe the updated caller map")
		}
	})
}

func TestOverlayVFSHasVirtualFile(t *testing.T) {
	t.Parallel()

	const alias = "C:/Link/source.ts"
	const canonical = "c:/Physical/source.ts"
	const baseOnly = "c:/Physical/base.ts"
	base := &stubOverlayBaseFS{
		FS:          osvfs.FS(),
		sensitivity: tspath.CaseSensitive,
		files: map[string]string{
			baseOnly: "export const base = 1;",
		},
		realPaths: map[string]string{
			alias: "C:/Physical/source.ts",
		},
	}

	overlay, ok := NewOverlayVFS(base, map[string]string{
		canonical: "export const virtual = 1;",
	}).(*OverlayVFS)
	if !ok {
		t.Fatal("NewOverlayVFS did not return *OverlayVFS")
	}

	if !overlay.HasVirtualFile(canonical) {
		t.Errorf("HasVirtualFile(%q) = false, want true", canonical)
	}
	if !overlay.HasVirtualFile("C:/Physical/source.ts") {
		t.Error("HasVirtualFile(alternate drive casing) = false, want true")
	}
	if !overlay.HasVirtualFile(alias) {
		t.Errorf("HasVirtualFile(%q) = false, want true for realpath alias", alias)
	}
	if overlay.HasVirtualFile(baseOnly) {
		t.Errorf("HasVirtualFile(%q) = true, want false for base-only file", baseOnly)
	}
	if overlay.HasVirtualFile("c:/Physical/missing.ts") {
		t.Error("HasVirtualFile(missing) = true, want false")
	}
}

type failingBOMSource struct {
	vfs.FS
	err error
}

func (fs failingBOMSource) ReadSourceBOM(string) (bool, error) {
	return false, fs.err
}

func TestRestoreSourceBOMForwardsUnderlyingError(t *testing.T) {
	t.Parallel()

	dir := tspath.NormalizePath(t.TempDir())
	path := tspath.ResolvePath(dir, "source.ts")
	base := failingBOMSource{FS: osvfs.FS(), err: &os.PathError{Op: "open", Path: path, Err: syscall.EMFILE}}
	overlayPath := tspath.ResolvePath(dir, "overlay.ts")
	inner := NewOverlayVFS(base, map[string]string{overlayPath: sourcebom.BOM + "x;"})
	overlay := NewOverlayVFS(inner, nil)
	if text, err := sourcebom.RestoreSourceBOM(overlay, path, "x;"); text != "" || !errors.Is(err, syscall.EMFILE) {
		t.Errorf("unavailable BOM returned (%q, %v)", text, err)
	}
	if text, err := sourcebom.RestoreSourceBOM(overlay, overlayPath, "x;"); text != sourcebom.BOM+"x;" || err != nil {
		t.Errorf("overlay BOM returned (%q, %v)", text, err)
	}
}

type realpathCountingTestFS struct {
	vfs.FS
	realpathCalls int
}

func (f *realpathCountingTestFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	f.realpathCalls++
	return f.FS.Realpath(path)
}

func TestOverlayVFS_EmptyOverlaySkipsRealpath(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	diskPath := writeOverlayTestFile(t, dir, "disk.ts", []byte("export const x = 1;\n"))
	rootedFile := tspath.RootedFilePathFromAbsolute(diskPath)
	counter := &realpathCountingTestFS{FS: osvfs.FS()}
	files := map[string]string{}
	overlay := NewOverlayVFS(counter, files)

	if !overlay.FileExists(rootedFile) {
		t.Fatalf("FileExists(%q) = false, want true", diskPath)
	}
	if overlay.Stat(rootedFile.AsPath()) == nil {
		t.Fatalf("Stat(%q) = nil, want FileInfo", diskPath)
	}
	if got, ok := overlay.ReadFile(rootedFile); !ok || got != "export const x = 1;\n" {
		t.Fatalf("ReadFile(%q) = (%q, %v), want disk content", diskPath, got, ok)
	}
	if counter.realpathCalls != 0 {
		t.Fatalf("empty overlay Realpath calls = %d, want 0", counter.realpathCalls)
	}

	// Mutating the caller's map after construction must still be observed live.
	files[diskPath] = "export const x = 2;\n"
	if got, ok := overlay.ReadFile(rootedFile); !ok || got != "export const x = 2;\n" {
		t.Fatalf("ReadFile(%q) after live insert = (%q, %v), want virtual content", diskPath, got, ok)
	}
}

func TestOverlayVFSFileExistsPositiveDiskFastPathAndRealpathFallback(t *testing.T) {
	t.Parallel()

	base := &stubOverlayBaseFS{
		sensitivity: tspath.CaseSensitive,
		files: map[string]string{
			"/repo/disk.ts":         "export const disk = 1;",
			"/repo/link/on-disk.ts": "export const diskOld = 1;",
		},
		realPaths: map[string]string{
			"/repo/disk.ts":         "/repo/disk.ts",
			"/repo/link/unsaved.ts": "/repo/real/unsaved.ts",
			"/repo/link/on-disk.ts": "/repo/real/on-disk.ts",
		},
	}
	overlay := NewTypedOverlayVFS(base, map[string]string{
		"/repo/direct.ts":       "export const direct = 1;",
		"/repo/real/unsaved.ts": "export const unsaved = 1;",
		"/repo/real/on-disk.ts": "export const virtualOverride = 2;",
	})

	// 1. Direct virtual file hits without calling Realpath.
	if !overlay.FileExists("/repo/direct.ts") {
		t.Fatal("FileExists(direct virtual) = false, want true")
	}
	if base.realpathN != 0 {
		t.Fatalf("direct virtual FileExists called Realpath %d times, want 0", base.realpathN)
	}

	// 2. Existing disk file takes positive fast path without calling Realpath.
	if !overlay.FileExists("/repo/disk.ts") {
		t.Fatal("FileExists(disk) = false, want true")
	}
	if base.realpathN != 0 {
		t.Fatalf("existing disk FileExists called Realpath %d times, want 0", base.realpathN)
	}

	// 3. Symlinked virtual file over missing disk path falls back to Realpath.
	if !overlay.FileExists("/repo/link/unsaved.ts") {
		t.Fatal("FileExists(symlinked virtual over missing disk) = false, want true")
	}
	if base.realpathN != 1 {
		t.Fatalf("disk-miss FileExists called Realpath %d times, want 1", base.realpathN)
	}

	// 4. Missing non-virtual file returns false after Realpath check.
	if overlay.FileExists("/repo/missing.ts") {
		t.Fatal("FileExists(missing) = true, want false")
	}
	if base.realpathN != 2 {
		t.Fatalf("missing FileExists called Realpath %d times, want 2", base.realpathN)
	}

	// 5. Empty overlay skips Realpath even on disk miss.
	empty := NewTypedOverlayVFS(base, nil)
	if empty.FileExists("/repo/missing.ts") {
		t.Fatal("empty overlay FileExists(missing) = true, want false")
	}
	if base.realpathN != 2 {
		t.Fatalf("empty overlay FileExists called Realpath %d times, want 2", base.realpathN)
	}

	// 6. ReadFile and Stat MUST still resolve Realpath before disk even when a
	// disk file exists at the symlinked path.
	if text, ok := overlay.ReadFile("/repo/link/on-disk.ts"); !ok || text != "export const virtualOverride = 2;" {
		t.Fatalf("ReadFile(symlinked override over disk) = (%q, %v), want virtual override", text, ok)
	}
	if info := overlay.Stat("/repo/link/on-disk.ts"); info == nil || info.Size() != int64(len("export const virtualOverride = 2;")) {
		t.Fatalf("Stat(symlinked override over disk) = %v, want virtual size", info)
	}
}
