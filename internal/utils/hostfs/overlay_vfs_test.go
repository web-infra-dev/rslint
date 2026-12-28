package hostfs

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
)

type sharedDirectoryEntriesFS struct {
	vfs.FS
	entries     vfs.Entries
	dirs        map[tspath.RootedDirectoryPath]bool
	sensitivity tspath.CaseSensitivity
}

func (fs *sharedDirectoryEntriesFS) CaseSensitivity() tspath.CaseSensitivity {
	return fs.sensitivity
}

func (fs *sharedDirectoryEntriesFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	return fs.dirs[path]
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
		dirs: map[tspath.RootedDirectoryPath]bool{
			"/repo/node_modules/react": true,
		},
		entries: vfs.Entries{
			Files:       []string{"file-00.ts", "file-01.ts", "index.ts"},
			Directories: []string{"nested"},
		},
	}
	return NewTypedOverlayVFS(base, virtualFiles).Snapshot()
}
