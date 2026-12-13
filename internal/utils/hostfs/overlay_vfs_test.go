package hostfs

import (
	"slices"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

type sharedDirectoryEntriesFS struct {
	vfs.FS
	entries     vfs.Entries
	sensitivity tspath.CaseSensitivity
}

func (fs *sharedDirectoryEntriesFS) CaseSensitivity() tspath.CaseSensitivity {
	return fs.sensitivity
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

