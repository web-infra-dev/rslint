package hostfs

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// writeTestFile writes bytes to a file under dir and returns the path in the
// normalized form the VFS layers key on.
func writeTestFile(t *testing.T, dir string, name string, contents []byte) string {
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
	markedOnDisk := writeTestFile(t, dir, "marked.ts", []byte(utils.BOM+"let a = 1;\n"))
	cleanOnDisk := writeTestFile(t, dir, "clean.ts", []byte("let a = 1;\n"))

	fs := NewOverlayVFS(osvfs.FS(), map[string]string{
		markedOnDisk: "let a = 1;\n",
		cleanOnDisk:  utils.BOM + "let a = 1;\n",
	})

	if utils.SourceHasBOM(fs, markedOnDisk) {
		t.Error("a clean overlay over a marked file reports a mark")
	}
	if !utils.SourceHasBOM(fs, cleanOnDisk) {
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
		base := newMemoryReadFS(nil)
		base.realPaths[alias] = "C:/Physical/source.ts"
		files := map[string]string{canonical: utils.BOM + "let value = 1;"}
		overlay := NewOverlayVFS(base, files)
		if !utils.SourceHasBOM(overlay, alias) {
			t.Fatal("realpath drive spelling lost the overlay utils.BOM")
		}
		if text, ok := overlay.ReadFile(alias); !ok || text != "let value = 1;" {
			t.Fatalf("realpath drive spelling lost the overlay text: %q, %v", text, ok)
		}
		files[canonical] = "let value = 20;"
		info := overlay.Stat(alias)
		if utils.SourceHasBOM(overlay, alias) || info == nil || info.Size() != int64(len(files[canonical])) {
			t.Fatal("utils.BOM and Stat did not observe the updated caller map")
		}
	})
}

func TestOverlayVFSHasVirtualFile(t *testing.T) {
	t.Parallel()

	const alias = "C:/Link/source.ts"
	const canonical = "c:/Physical/source.ts"
	const baseOnly = "c:/Physical/base.ts"
	base := newMemoryReadFS(map[string]string{
		baseOnly: "export const base = 1;",
	})
	base.realPaths[alias] = "C:/Physical/source.ts"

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
	inner := NewOverlayVFS(base, map[string]string{overlayPath: utils.BOM + "x;"})
	overlay := NewOverlayVFS(inner, nil)
	if text, err := utils.RestoreSourceBOM(overlay, path, "x;"); text != "" || !errors.Is(err, syscall.EMFILE) {
		t.Errorf("unavailable utils.BOM returned (%q, %v)", text, err)
	}
	if text, err := utils.RestoreSourceBOM(overlay, overlayPath, "x;"); text != utils.BOM+"x;" || err != nil {
		t.Errorf("overlay utils.BOM returned (%q, %v)", text, err)
	}
}

type countingBOMSource struct {
	vfs.FS
	calls      atomic.Int64
	fallbackFn func(path string) (bool, error)
}

func (f *countingBOMSource) ReadSourceBOM(path string) (bool, error) {
	f.calls.Add(1)
	if f.fallbackFn != nil {
		return f.fallbackFn(path)
	}
	return utils.ReadSourceBOM(f.FS, path)
}

func encodeTestUTF16(text string, order binary.ByteOrder) []byte {
	units := utf16.Encode([]rune(text))
	out := make([]byte, len(units)*2)
	for i, u := range units {
		order.PutUint16(out[i*2:], u)
	}
	return out
}

func TestBOMTrackingDiskFSParityAndZeroReopen(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cases := []struct {
		name     string
		fileName string
		raw      []byte
		wantText string
		wantBOM  bool
	}{
		{
			name:     "utf-8 utils.BOM",
			fileName: "utf8-bom.ts",
			raw:      []byte(utils.BOM + "#!/usr/bin/env node\nlet a = 1;\n"),
			wantText: "#!/usr/bin/env node\nlet a = 1;\n",
			wantBOM:  true,
		},
		{
			name:     "utf-8 utils.BOM only",
			fileName: "utf8-bom-only.ts",
			raw:      []byte(utils.BOM),
			wantText: "",
			wantBOM:  true,
		},
		{
			name:     "double utf-8 utils.BOM",
			fileName: "double-bom.ts",
			raw:      []byte(utils.BOM + utils.BOM + "let a = 1;\n"),
			wantText: utils.BOM + "let a = 1;\n",
			wantBOM:  true,
		},
		{
			name:     "utf-16le utils.BOM",
			fileName: "utf16le.ts",
			raw:      append([]byte{0xFF, 0xFE}, encodeTestUTF16("const s = '日本😀';\n", binary.LittleEndian)...),
			wantText: "const s = '日本😀';\n",
			wantBOM:  true,
		},
		{
			name:     "utf-16le utils.BOM only",
			fileName: "utf16le-only.ts",
			raw:      []byte{0xFF, 0xFE},
			wantText: "",
			wantBOM:  true,
		},
		{
			name:     "utf-16le utils.BOM odd trailing byte",
			fileName: "utf16le-odd.ts",
			raw:      []byte{0xFF, 0xFE, 'a', 0x00, 'x'},
			wantText: "a",
			wantBOM:  true,
		},
		{
			name:     "utf-16be utils.BOM",
			fileName: "utf16be.ts",
			raw:      append([]byte{0xFE, 0xFF}, encodeTestUTF16("const s = '日本';\n", binary.BigEndian)...),
			wantText: "const s = '日本';\n",
			wantBOM:  true,
		},
		{
			name:     "utf-16be utils.BOM only",
			fileName: "utf16be-only.ts",
			raw:      []byte{0xFE, 0xFF},
			wantText: "",
			wantBOM:  true,
		},
		{
			name:     "no utils.BOM",
			fileName: "clean.ts",
			raw:      []byte("const 日本 = 1;\n"),
			wantText: "const 日本 = 1;\n",
			wantBOM:  false,
		},
		{
			name:     "empty file",
			fileName: "empty.ts",
			raw:      nil,
			wantText: "",
			wantBOM:  false,
		},
		{
			name:     "one byte",
			fileName: "short.ts",
			raw:      []byte{0xFF},
			wantText: "\xFF",
			wantBOM:  false,
		},
		{
			name:     "truncated utf-8 utils.BOM",
			fileName: "truncated-bom.ts",
			raw:      []byte{0xEF, 0xBB},
			wantText: "\xEF\xBB",
			wantBOM:  false,
		},
	}

	fallback := &countingBOMSource{FS: osvfs.FS()}
	fsys := BundledFS(CachedFS(newBOMTrackingDiskFS(fallback, nil)))
	baselineFS := osvfs.FS()

	type readRecord struct {
		path string
		text string
	}
	records := make([]readRecord, len(cases))

	for i, tc := range cases {
		path := writeTestFile(t, dir, tc.fileName, tc.raw)

		wantFile, wantFileOK := baselineFS.ReadFile(tspath.RootedFilePathFromAbsolute(path))
		wantDiskBOM, wantDiskBOMErr := utils.ReadSourceBOM(baselineFS, path)
		if !wantFileOK || wantDiskBOMErr != nil {
			t.Fatalf("%s: baseline osvfs failed: ok=%v err=%v", tc.name, wantFileOK, wantDiskBOMErr)
		}

		gotText, gotOK := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(path))
		if !gotOK || gotText != tc.wantText || gotText != wantFile {
			t.Fatalf("%s: ReadFile = (%q, %v), want (%q, true) and osvfs %q", tc.name, gotText, gotOK, tc.wantText, wantFile)
		}
		if tc.wantBOM != wantDiskBOM {
			t.Fatalf("%s: test expectation utils.BOM=%v disagrees with osvfs utils.BOM=%v", tc.name, tc.wantBOM, wantDiskBOM)
		}

		records[i] = readRecord{path: path, text: gotText}
	}

	// Mutate and remove files on disk after ReadFile to prove ReadSourceBOM and
	// RestoreSourceBOM serve the snapshot captured during ReadFile with zero
	// extra disk opens.
	for i, rec := range records {
		if i%2 == 0 {
			if err := os.Remove(rec.path); err != nil {
				t.Fatalf("remove %s: %v", rec.path, err)
			}
		} else {
			flipped := []byte("overwritten-without-bom")
			if !cases[i].wantBOM {
				flipped = []byte(utils.BOM + "overwritten-with-bom")
			}
			if err := os.WriteFile(rec.path, flipped, 0o644); err != nil {
				t.Fatalf("overwrite %s: %v", rec.path, err)
			}
		}
	}

	for i, tc := range cases {
		rec := records[i]
		gotBOM, err := utils.ReadSourceBOM(fsys, rec.path)
		if err != nil || gotBOM != tc.wantBOM {
			t.Errorf("%s: ReadSourceBOM = (%v, %v), want (%v, nil)", tc.name, gotBOM, err, tc.wantBOM)
		}
		if utils.SourceHasBOM(fsys, rec.path) != tc.wantBOM {
			t.Errorf("%s: SourceHasBOM = %v, want %v", tc.name, !tc.wantBOM, tc.wantBOM)
		}
		wantRestore := rec.text
		if tc.wantBOM {
			wantRestore = utils.BOM + rec.text
		}
		restored, err := utils.RestoreSourceBOM(fsys, rec.path, rec.text)
		if err != nil || restored != wantRestore {
			t.Errorf("%s: RestoreSourceBOM = (%q, %v), want (%q, nil)", tc.name, restored, err, wantRestore)
		}
	}

	if opens := fallback.calls.Load(); opens != 0 {
		t.Fatalf("fallback disk opens = %d, want 0 after ReadFile", opens)
	}
}

func TestBOMTrackingDiskFSUnreadFallbackAndErrors(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	marked := writeTestFile(t, dir, "marked.ts", []byte(utils.BOM+"let x = 1;\n"))
	clean := writeTestFile(t, dir, "clean.ts", []byte("let x = 1;\n"))
	missing := tspath.NormalizePath(filepath.Join(dir, "missing.ts"))

	fallback := &countingBOMSource{FS: osvfs.FS()}
	fsys := BundledFS(CachedFS(newBOMTrackingDiskFS(fallback, nil)))

	// Unread files fall back to disk probing.
	if has, err := utils.ReadSourceBOM(fsys, marked); !has || err != nil {
		t.Fatalf("unread marked file = (%v, %v), want (true, nil)", has, err)
	}
	if has, err := utils.ReadSourceBOM(fsys, clean); has || err != nil {
		t.Fatalf("unread clean file = (%v, %v), want (false, nil)", has, err)
	}
	if fallback.calls.Load() != 2 {
		t.Fatalf("unread fallback opens = %d, want 2", fallback.calls.Load())
	}

	// Missing files and directories return ok=false on ReadFile and do not error
	// on missing-file ReadSourceBOM.
	if _, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(missing)); ok {
		t.Fatal("ReadFile succeeded for missing file")
	}
	if has, err := utils.ReadSourceBOM(fsys, missing); has || err != nil {
		t.Fatalf("missing ReadSourceBOM = (%v, %v), want (false, nil)", has, err)
	}
	if _, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(tspath.NormalizePath(dir))); ok {
		t.Fatal("ReadFile succeeded for directory")
	}

	// Underlying utils.BOMSource errors must pass through BundledFS(CachedFS(tracker))
	// for unread paths, failed reads, and reads that fail after a previous hit.
	t.Run("error forwarding and failed read invalidation", func(t *testing.T) {
		t.Parallel()

		failNext := false
		emfileErr := &os.PathError{Op: "open", Path: marked, Err: syscall.EMFILE}
		base := failingBOMSource{FS: osvfs.FS(), err: emfileErr}
		errTracker := newBOMTrackingDiskFS(base, func(rootName string, rest string) ([]byte, error) {
			if failNext {
				return nil, os.ErrPermission
			}
			return os.ReadFile(filepath.Join(rootName, rest))
		})
		wrapped := BundledFS(CachedFS(errTracker))

		// Unread path forwards underlying utils.BOMSource error.
		if text, err := utils.RestoreSourceBOM(wrapped, marked, "let x = 1;\n"); text != "" || !errors.Is(err, syscall.EMFILE) {
			t.Fatalf("unread RestoreSourceBOM = (%q, %v), want EMFILE", text, err)
		}

		// Failed initial ReadFile must not cache false and mask the error.
		failNext = true
		if _, ok := wrapped.ReadFile(tspath.RootedFilePathFromAbsolute(marked)); ok {
			t.Fatal("ReadFile unexpectedly succeeded while failing")
		}
		if text, err := utils.RestoreSourceBOM(wrapped, marked, "let x = 1;\n"); text != "" || !errors.Is(err, syscall.EMFILE) {
			t.Fatalf("post-failure RestoreSourceBOM = (%q, %v), want EMFILE", text, err)
		}

		// Successful ReadFile caches utils.BOM; a later failed ReadFile invalidates it.
		failNext = false
		if text, ok := wrapped.ReadFile(tspath.RootedFilePathFromAbsolute(marked)); !ok || text != "let x = 1;\n" {
			t.Fatalf("ReadFile = (%q, %v), want success", text, ok)
		}
		if text, err := utils.RestoreSourceBOM(wrapped, marked, "let x = 1;\n"); text != utils.BOM+"let x = 1;\n" || err != nil {
			t.Fatalf("cached RestoreSourceBOM = (%q, %v), want marked text", text, err)
		}

		failNext = true
		if _, ok := wrapped.ReadFile(tspath.RootedFilePathFromAbsolute(marked)); ok {
			t.Fatal("second ReadFile unexpectedly succeeded while failing")
		}
		if text, err := utils.RestoreSourceBOM(wrapped, marked, "let x = 1;\n"); text != "" || !errors.Is(err, syscall.EMFILE) {
			t.Fatalf("invalidated RestoreSourceBOM = (%q, %v), want EMFILE", text, err)
		}
	})

	// Non-absolute ReadFile panics just like osvfs.FS().
	t.Run("non-absolute path panics", func(t *testing.T) {
		t.Parallel()
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("ReadFile on relative path did not panic")
			}
		}()
		NewDiskFSWithBOM().ReadFile("relative/file.ts")
	})
}

func TestBundledFSReadSourceBOM(t *testing.T) {
	t.Parallel()

	sentinel := &os.PathError{Op: "open", Path: "/sentinel.ts", Err: syscall.EMFILE}
	fsys := BundledFS(CachedFS(failingBOMSource{FS: osvfs.FS(), err: sentinel}))

	if bundled.Embedded {
		libFile := tspath.CombinePaths(bundled.LibPath().AsString(), "lib.d.ts")
		if _, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(libFile)); !ok {
			t.Fatalf("ReadFile(%q) failed", libFile)
		}
		if has, err := utils.ReadSourceBOM(fsys, libFile); has || err != nil {
			t.Fatalf("bundled utils.ReadSourceBOM(%q) = (%v, %v), want (false, nil)", libFile, has, err)
		}
	}

	if has, err := utils.ReadSourceBOM(fsys, "/sentinel.ts"); has || !errors.Is(err, syscall.EMFILE) {
		t.Fatalf("non-bundled ReadSourceBOM = (%v, %v), want (false, EMFILE)", has, err)
	}
}

// A new cache per subtest makes each operation the first write to a
// previously read-only view.
func TestCachedDiskFSRefreshesMetadataOnMutation(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"write", "append", "remove", "chtimes"} {
		t.Run(op, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(tspath.NormalizePath(dir), "file.ts"))
			if op != "write" {
				writeTestFile(t, dir, "file.ts", []byte("a"))
			}
			disk := NewCachedDiskFS()
			normDir := tspath.NormalizePath(dir)
			before := disk.Stat(path.AsPath())
			beforeEntries := VFSGetAccessibleEntriesWithCompleteness(disk, normDir)
			if disk.FileExists(path) != (op != "write") || (before != nil) != (op != "write") ||
				slices.Contains(beforeEntries.Files, "file.ts") != (op != "write") ||
				beforeEntries.IsComplete() != (op != "write") {
				t.Fatal("unexpected initial state")
			}
			var err error
			switch op {
			case "write":
				err = disk.WriteFile(path, "x")
			case "append":
				err = disk.AppendFile(path, "b")
			case "remove":
				err = disk.Remove(path.AsPath())
			case "chtimes":
				ts := time.Unix(1700000000, 0)
				err = disk.Chtimes(path.AsPath(), ts, ts)
			}
			if err != nil {
				t.Fatal(err)
			}
			actual := osvfs.FS().Stat(path.AsPath())
			got := disk.Stat(path.AsPath())
			if disk.FileExists(path) != (actual != nil) || (got != nil) != (actual != nil) {
				t.Fatalf("post-mutation metadata disagrees with disk: got %v, want %v", got, actual)
			}
			if got != nil && (got.Size() != actual.Size() || !got.ModTime().Equal(actual.ModTime())) {
				t.Fatalf("post-mutation Stat = %v, want %v", got, actual)
			}
			dirEntries := VFSGetAccessibleEntriesWithCompleteness(disk, normDir)
			wantPresent := actual != nil
			hasFile := slices.Contains(dirEntries.Files, "file.ts")
			if hasFile != wantPresent || dirEntries.IsComplete() != wantPresent {
				t.Fatalf("post-mutation directory entries = %+v, want present=%v", dirEntries, wantPresent)
			}
		})
	}
}

func TestBOMTrackingDiskFSInvalidationAndFixGenerations(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	fileA := writeTestFile(t, dir, "a.ts", []byte(utils.BOM+"var a = 1;\n"))
	fileB := writeTestFile(t, dir, "b.ts", []byte(utils.BOM+"var b = 1;\n"))
	emptyFile := writeTestFile(t, dir, "empty.ts", nil)

	subDir := filepath.Join(dir, "nested")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	nestedFile := writeTestFile(t, subDir, "child.ts", []byte(utils.BOM+"export {};\n"))

	fallback := &countingBOMSource{FS: osvfs.FS()}
	fsys := BundledFS(CachedFS(newBOMTrackingDiskFS(fallback, nil)))

	// CachedFS must not promote ClearCache without invalidating bomTrackingDiskFS.
	if _, hasClearCache := CachedFS(NewDiskFSWithBOM()).(interface{ ClearCache() }); hasClearCache {
		t.Fatal("CachedFS unexpectedly exposed ClearCache")
	}

	// Trailing-slash ReadFile normalizes to the same key.
	if _, ok := fsys.ReadFile(tspath.RootedFilePath(fileB + "/")); !ok {
		t.Fatal("ReadFile(fileB/) failed")
	}
	if has, err := utils.ReadSourceBOM(fsys, fileB); !has || err != nil || fallback.calls.Load() != 0 {
		t.Fatalf("utils.ReadSourceBOM(fileB) after trailing-slash read = (%v, %v) calls=%d, want (true, nil) calls=0", has, err, fallback.calls.Load())
	}

	// WriteFile invalidates cached utils.BOM in both directions.
	if _, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(fileA)); !ok {
		t.Fatal("ReadFile(fileA) failed")
	}
	if has, err := utils.ReadSourceBOM(fsys, fileA); !has || err != nil {
		t.Fatalf("initial utils.ReadSourceBOM(fileA) = (%v, %v), want (true, nil)", has, err)
	}
	if err := fsys.WriteFile(tspath.RootedFilePathFromAbsolute(fileA), "let a = 1;\n"); err != nil {
		t.Fatalf("WriteFile(fileA) unmarked: %v", err)
	}
	if has, err := utils.ReadSourceBOM(fsys, fileA); has || err != nil {
		t.Fatalf("post-WriteFile unmarked utils.ReadSourceBOM(fileA) = (%v, %v), want (false, nil)", has, err)
	}
	if err := fsys.WriteFile(tspath.RootedFilePathFromAbsolute(fileA), utils.BOM+"let a = 1;\n"); err != nil {
		t.Fatalf("WriteFile(fileA) marked: %v", err)
	}
	if has, err := utils.ReadSourceBOM(fsys, fileA); !has || err != nil {
		t.Fatalf("post-WriteFile marked utils.ReadSourceBOM(fileA) = (%v, %v), want (true, nil)", has, err)
	}

	// AppendFile invalidates cached utils.BOM (empty file gaining a utils.BOM).
	if _, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(emptyFile)); !ok {
		t.Fatal("ReadFile(emptyFile) failed")
	}
	if has, err := utils.ReadSourceBOM(fsys, emptyFile); has || err != nil {
		t.Fatalf("initial utils.ReadSourceBOM(emptyFile) = (%v, %v), want (false, nil)", has, err)
	}
	if err := fsys.AppendFile(tspath.RootedFilePathFromAbsolute(emptyFile), utils.BOM+"const x = 1;\n"); err != nil {
		t.Fatalf("AppendFile(emptyFile): %v", err)
	}
	if has, err := utils.ReadSourceBOM(fsys, emptyFile); !has || err != nil {
		t.Fatalf("post-AppendFile utils.ReadSourceBOM(emptyFile) = (%v, %v), want (true, nil)", has, err)
	}

	// Remove invalidates both direct files and descendants of a removed directory.
	if _, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(nestedFile)); !ok {
		t.Fatal("ReadFile(nestedFile) failed")
	}
	if has, err := utils.ReadSourceBOM(fsys, nestedFile); !has || err != nil {
		t.Fatalf("initial utils.ReadSourceBOM(nestedFile) = (%v, %v), want (true, nil)", has, err)
	}
	if err := fsys.Remove(tspath.RootedPathFromAbsolute(tspath.NormalizePath(subDir))); err != nil {
		t.Fatalf("Remove(subDir): %v", err)
	}
	if has, err := utils.ReadSourceBOM(fsys, nestedFile); has || err != nil {
		t.Fatalf("post-Remove utils.ReadSourceBOM(nestedFile) = (%v, %v), want (false, nil)", has, err)
	}

	// Multi-pass --fix: in-memory overlay supersedes pass 1's cached disk utils.BOM
	// for edited files while preserving pass 1's snapshot for unedited siblings,
	// and a fresh generation observes newly written disk contents.
	gen1 := NewCachedDiskFS()
	if _, ok := gen1.ReadFile(tspath.RootedFilePathFromAbsolute(fileA)); !ok {
		t.Fatal("gen1 ReadFile(fileA) failed")
	}
	if _, ok := gen1.ReadFile(tspath.RootedFilePathFromAbsolute(fileB)); !ok {
		t.Fatal("gen1 ReadFile(fileB) failed")
	}

	pass2 := NewOverlayVFS(gen1, map[string]string{
		fileA: "let a = 1;\n",
	})
	if has, err := utils.ReadSourceBOM(pass2, fileA); has || err != nil {
		t.Fatalf("pass2 overlay utils.ReadSourceBOM(fileA) = (%v, %v), want (false, nil)", has, err)
	}
	if has, err := utils.ReadSourceBOM(pass2, fileB); !has || err != nil {
		t.Fatalf("pass2 sibling utils.ReadSourceBOM(fileB) = (%v, %v), want (true, nil)", has, err)
	}

	if err := os.WriteFile(fileA, []byte("let a = 1;\n"), 0o644); err != nil {
		t.Fatalf("commit fileA: %v", err)
	}
	gen2 := NewCachedDiskFS()
	if text, ok := gen2.ReadFile(tspath.RootedFilePathFromAbsolute(fileA)); !ok || text != "let a = 1;\n" {
		t.Fatalf("gen2 ReadFile(fileA) = (%q, %v), want unmarked committed text", text, ok)
	}
	if has, err := utils.ReadSourceBOM(gen2, fileA); has || err != nil {
		t.Fatalf("gen2 utils.ReadSourceBOM(fileA) = (%v, %v), want (false, nil)", has, err)
	}
}

type stubCaseSensitivityFS struct {
	vfs.FS
	caseSensitive bool
}

func (f stubCaseSensitivityFS) CaseSensitivity() tspath.CaseSensitivity {
	if f.caseSensitive {
		return tspath.CaseSensitive
	}
	return tspath.CaseInsensitive
}

func TestBOMTrackingDiskFSCaseSensitivityAndWindowsPaths(t *testing.T) {
	t.Parallel()

	t.Run("case-insensitive Windows drive paths", func(t *testing.T) {
		t.Parallel()

		fallback := &countingBOMSource{
			FS: stubCaseSensitivityFS{FS: osvfs.FS(), caseSensitive: false},
			fallbackFn: func(path string) (bool, error) {
				if path == `c:/repo/src/file.ts` {
					return true, nil
				}
				return false, nil
			},
		}
		tracker := newBOMTrackingDiskFS(
			fallback,
			func(rootName string, rest string) ([]byte, error) {
				if rootName != "C:/" || rest != "Repo/Src/File.ts" {
					return nil, os.ErrNotExist
				}
				return []byte(utils.BOM + "export const x = 1;\n"), nil
			},
		)
		fsys := BundledFS(CachedFS(tracker))

		if text, ok := fsys.ReadFile(`C:\Repo\Src\File.ts`); !ok || text != "export const x = 1;\n" {
			t.Fatalf("ReadFile Windows path = (%q, %v)", text, ok)
		}

		for _, query := range []string{
			`C:\Repo\Src\File.ts`,
			`C:/Repo/Src/File.ts`,
			`c:/Repo/Src/File.ts`,
			`c:\Repo\Src\File.ts`,
			`C:/Repo/Src/File.ts/`,
			`C:/Repo/other/../Src/File.ts`,
		} {
			if has, err := utils.ReadSourceBOM(fsys, query); !has || err != nil {
				t.Errorf("utils.ReadSourceBOM(%q) = (%v, %v), want (true, nil)", query, has, err)
			}
		}
		if opens := fallback.calls.Load(); opens != 0 {
			t.Fatalf("same-case Windows path fallback opens = %d, want 0", opens)
		}

		// Alternate directory/file casing safely misses the exact-case cache and
		// falls back to the underlying FS instead of colliding with distinct-case
		// siblings.
		if has, err := utils.ReadSourceBOM(fsys, `c:/repo/src/file.ts`); !has || err != nil {
			t.Fatalf("alternate-case ReadSourceBOM = (%v, %v), want (true, nil)", has, err)
		}
		if opens := fallback.calls.Load(); opens != 1 {
			t.Fatalf("alternate-case fallback opens = %d, want 1", opens)
		}
	})

	t.Run("mixed-volume case-sensitive siblings on case-insensitive OS", func(t *testing.T) {
		t.Parallel()

		fallback := &countingBOMSource{
			FS:         stubCaseSensitivityFS{FS: osvfs.FS(), caseSensitive: false},
			fallbackFn: func(string) (bool, error) { return false, nil },
		}
		tracker := newBOMTrackingDiskFS(
			fallback,
			func(rootName string, rest string) ([]byte, error) {
				if rootName != "/" {
					return nil, os.ErrNotExist
				}
				switch rest {
				case "Volumes/CaseSensitive/Model.ts":
					return []byte(utils.BOM + "export const upper = 1;\n"), nil
				case "Volumes/CaseSensitive/model.ts":
					return []byte("export const lower = 1;\n"), nil
				default:
					return nil, os.ErrNotExist
				}
			},
		)
		fsys := BundledFS(CachedFS(tracker))

		const upperPath = "/Volumes/CaseSensitive/Model.ts"
		const lowerPath = "/Volumes/CaseSensitive/model.ts"

		if text, ok := fsys.ReadFile(upperPath); !ok || text != "export const upper = 1;\n" {
			t.Fatalf("ReadFile(%q) = (%q, %v)", upperPath, text, ok)
		}
		if text, ok := fsys.ReadFile(lowerPath); !ok || text != "export const lower = 1;\n" {
			t.Fatalf("ReadFile(%q) = (%q, %v)", lowerPath, text, ok)
		}

		if has, err := utils.ReadSourceBOM(fsys, upperPath); !has || err != nil {
			t.Fatalf("utils.ReadSourceBOM(%q) = (%v, %v), want (true, nil)", upperPath, has, err)
		}
		if has, err := utils.ReadSourceBOM(fsys, lowerPath); has || err != nil {
			t.Fatalf("utils.ReadSourceBOM(%q) = (%v, %v), want (false, nil)", lowerPath, has, err)
		}
		if opens := fallback.calls.Load(); opens != 0 {
			t.Fatalf("fallback opens = %d, want 0", opens)
		}
	})

	t.Run("case-sensitive POSIX paths stay distinct", func(t *testing.T) {
		t.Parallel()

		fallback := &countingBOMSource{
			FS:         stubCaseSensitivityFS{FS: osvfs.FS(), caseSensitive: true},
			fallbackFn: func(string) (bool, error) { return false, nil },
		}
		tracker := newBOMTrackingDiskFS(
			fallback,
			func(rootName string, rest string) ([]byte, error) {
				if rootName != "/" || rest != "Repo/File.ts" {
					return nil, os.ErrNotExist
				}
				return []byte(utils.BOM + "export const x = 1;\n"), nil
			},
		)
		fsys := BundledFS(CachedFS(tracker))

		if text, ok := fsys.ReadFile("/Repo/File.ts"); !ok || text != "export const x = 1;\n" {
			t.Fatalf("ReadFile POSIX path = (%q, %v)", text, ok)
		}
		if has, err := utils.ReadSourceBOM(fsys, "/Repo/File.ts"); !has || err != nil {
			t.Fatalf("exact case ReadSourceBOM = (%v, %v), want (true, nil)", has, err)
		}
		if fallback.calls.Load() != 0 {
			t.Fatalf("exact case fallback opens = %d, want 0", fallback.calls.Load())
		}
		if has, err := utils.ReadSourceBOM(fsys, "/Repo/file.ts"); has || err != nil {
			t.Fatalf("different case ReadSourceBOM = (%v, %v), want (false, nil)", has, err)
		}
		if fallback.calls.Load() != 1 {
			t.Fatalf("different case fallback opens = %d, want 1", fallback.calls.Load())
		}
	})
}

func TestBOMTrackingDiskFSConcurrent(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	const fileCount = 16
	paths := make([]string, fileCount)
	for i := range fileCount {
		content := "export const v = 1;\n"
		if i%2 == 0 {
			content = utils.BOM + content
		}
		paths[i] = writeTestFile(t, dir, "file-"+string(rune('a'+i))+".ts", []byte(content))
	}
	mutablePath := writeTestFile(t, dir, "mutable.ts", []byte(utils.BOM+"export const m = 1;\n"))

	fsys := NewCachedDiskFS()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for round := range 20 {
			content := "export const m = 1;\n"
			if round%2 == 0 {
				content = utils.BOM + content
			}
			_ = fsys.WriteFile(tspath.RootedFilePathFromAbsolute(mutablePath), content)
			_, _ = fsys.ReadFile(tspath.RootedFilePathFromAbsolute(mutablePath))
			_, _ = utils.ReadSourceBOM(fsys, mutablePath)
		}
	}()
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for round := range 20 {
				idx := (worker + round) % fileCount
				path := paths[idx]
				wantBOM := idx%2 == 0
				text, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(path))
				if !ok || text != "export const v = 1;\n" {
					t.Errorf("worker %d ReadFile(%s) = (%q, %v)", worker, path, text, ok)
					return
				}
				gotBOM, err := utils.ReadSourceBOM(fsys, path)
				if err != nil || gotBOM != wantBOM {
					t.Errorf("worker %d utils.ReadSourceBOM(%s) = (%v, %v), want (%v, nil)", worker, path, gotBOM, err, wantBOM)
					return
				}
				wantText := text
				if wantBOM {
					wantText = utils.BOM + text
				}
				if restored, err := utils.RestoreSourceBOM(fsys, path, text); err != nil || restored != wantText {
					t.Errorf("worker %d utils.RestoreSourceBOM(%s) = (%q, %v), want (%q, nil)", worker, path, restored, err, wantText)
					return
				}
				_, _ = utils.ReadSourceBOM(fsys, mutablePath)
			}
		}(g)
	}
	wg.Wait()
}

func TestBOMTrackingDiskFSConcurrentMutationRace(t *testing.T) {
	t.Parallel()

	t.Run("WriteFile invalidates in-flight ReadFile", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		path := writeTestFile(t, dir, "race.ts", []byte(utils.BOM+"let a = 1;\n"))

		readStarted := make(chan struct{})
		releaseRead := make(chan struct{})
		tracker := newBOMTrackingDiskFS(osvfs.FS(), func(rootName string, rest string) ([]byte, error) {
			raw, err := os.ReadFile(filepath.Join(rootName, rest))
			close(readStarted)
			<-releaseRead
			return raw, err
		})

		type readResult struct {
			text string
			ok   bool
		}
		done := make(chan readResult, 1)
		go func() {
			text, ok := tracker.ReadFile(tspath.RootedFilePathFromAbsolute(path))
			done <- readResult{text: text, ok: ok}
		}()

		<-readStarted
		if err := tracker.WriteFile(tspath.RootedFilePathFromAbsolute(path), "let a = 2;\n"); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		close(releaseRead)

		res := <-done
		if !res.ok || res.text != "let a = 1;\n" {
			t.Fatalf("in-flight ReadFile = (%q, %v), want (%q, true)", res.text, res.ok, "let a = 1;\n")
		}
		if has, err := utils.ReadSourceBOM(tracker, path); has || err != nil {
			t.Fatalf("ReadSourceBOM after concurrent WriteFile = (%v, %v), want (false, nil)", has, err)
		}
	})

	t.Run("Remove invalidates in-flight ReadFile", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		path := writeTestFile(t, dir, "removed.ts", []byte(utils.BOM+"let a = 1;\n"))

		readStarted := make(chan struct{})
		releaseRead := make(chan struct{})
		tracker := newBOMTrackingDiskFS(osvfs.FS(), func(rootName string, rest string) ([]byte, error) {
			raw, err := os.ReadFile(filepath.Join(rootName, rest))
			close(readStarted)
			<-releaseRead
			return raw, err
		})

		done := make(chan bool, 1)
		go func() {
			_, ok := tracker.ReadFile(tspath.RootedFilePathFromAbsolute(path))
			done <- ok
		}()

		<-readStarted
		if err := tracker.Remove(tspath.RootedPathFromAbsolute(path)); err != nil {
			t.Fatalf("Remove: %v", err)
		}
		close(releaseRead)
		if !<-done {
			t.Fatal("in-flight ReadFile unexpectedly failed")
		}

		if has, err := utils.ReadSourceBOM(tracker, path); has || err != nil {
			t.Fatalf("ReadSourceBOM after concurrent Remove = (%v, %v), want (false, nil)", has, err)
		}
	})

	t.Run("stale failed ReadFile does not evict newer epoch", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		path := tspath.NormalizePath(filepath.Join(dir, "created.ts"))

		readStarted := make(chan struct{})
		releaseRead := make(chan struct{})
		var calls atomic.Int32
		fallback := &countingBOMSource{FS: osvfs.FS()}
		tracker := newBOMTrackingDiskFS(fallback, func(rootName string, rest string) ([]byte, error) {
			if calls.Add(1) == 1 {
				close(readStarted)
				<-releaseRead
				return nil, os.ErrNotExist
			}
			return os.ReadFile(filepath.Join(rootName, rest))
		})

		done := make(chan bool, 1)
		go func() {
			_, ok := tracker.ReadFile(tspath.RootedFilePathFromAbsolute(path))
			done <- ok
		}()

		<-readStarted
		if err := tracker.WriteFile(tspath.RootedFilePathFromAbsolute(path), utils.BOM+"let created = 1;\n"); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if text, ok := tracker.ReadFile(tspath.RootedFilePathFromAbsolute(path)); !ok || text != "let created = 1;\n" {
			t.Fatalf("newer ReadFile = (%q, %v), want success", text, ok)
		}
		close(releaseRead)
		if <-done {
			t.Fatal("stale ReadFile unexpectedly succeeded")
		}

		if has, err := utils.ReadSourceBOM(tracker, path); !has || err != nil {
			t.Fatalf("ReadSourceBOM after stale failure = (%v, %v), want (true, nil)", has, err)
		}
		if opens := fallback.calls.Load(); opens != 0 {
			t.Fatalf("fallback opens = %d, want 0 (newer epoch entry evicted)", opens)
		}
	})
}

func TestBOMTrackingDiskFSSymlinkAliasInvalidation(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	realPath := writeTestFile(t, dir, "real.ts", []byte(utils.BOM+"let a = 1;\n"))
	linkPath := tspath.NormalizePath(filepath.Join(dir, "link.ts"))
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	fsys := NewCachedDiskFS()
	if text, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(linkPath)); !ok || text != "let a = 1;\n" {
		t.Fatalf("ReadFile(linkPath) = (%q, %v), want (%q, true)", text, ok, "let a = 1;\n")
	}
	if has, err := utils.ReadSourceBOM(fsys, linkPath); !has || err != nil {
		t.Fatalf("initial utils.ReadSourceBOM(linkPath) = (%v, %v), want (true, nil)", has, err)
	}

	if err := fsys.WriteFile(tspath.RootedFilePathFromAbsolute(realPath), "let a = 2;\n"); err != nil {
		t.Fatalf("WriteFile(realPath): %v", err)
	}
	if has, err := utils.ReadSourceBOM(fsys, linkPath); has || err != nil {
		t.Fatalf("post-WriteFile utils.ReadSourceBOM(linkPath) = (%v, %v), want (false, nil)", has, err)
	}
}

func TestBOMTrackingDiskFSRelativeRemoveInvalidation(t *testing.T) {
	dir := t.TempDir()
	subDir := filepath.Join(dir, "subdir")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir subdir: %v", err)
	}
	childPath := writeTestFile(t, subDir, "child.ts", []byte(utils.BOM+"export const x = 1;\n"))

	t.Chdir(dir)

	fsys := NewCachedDiskFS()
	if text, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(childPath)); !ok || text != "export const x = 1;\n" {
		t.Fatalf("ReadFile(childPath) = (%q, %v), want success", text, ok)
	}
	if has, err := utils.ReadSourceBOM(fsys, childPath); !has || err != nil {
		t.Fatalf("initial utils.ReadSourceBOM(childPath) = (%v, %v), want (true, nil)", has, err)
	}

	if err := fsys.Remove("subdir"); err != nil {
		t.Fatalf("Remove(\"subdir\"): %v", err)
	}
	if has, err := utils.ReadSourceBOM(fsys, childPath); has || err != nil {
		t.Fatalf("post-Remove utils.ReadSourceBOM(childPath) = (%v, %v), want (false, nil)", has, err)
	}
}

func TestReadDiskFileWithBOM(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cases := []struct {
		name     string
		fileName string
		raw      []byte
		want     string
	}{
		{
			name:     "utf-8 utils.BOM",
			fileName: "utf8-bom.ts",
			raw:      []byte(utils.BOM + "let a = 1;\n"),
			want:     utils.BOM + "let a = 1;\n",
		},
		{
			name:     "utf-8 utils.BOM only",
			fileName: "utf8-bom-only.ts",
			raw:      []byte(utils.BOM),
			want:     utils.BOM,
		},
		{
			name:     "double utf-8 utils.BOM",
			fileName: "double-bom.ts",
			raw:      []byte(utils.BOM + utils.BOM + "let a = 1;\n"),
			want:     utils.BOM + utils.BOM + "let a = 1;\n",
		},
		{
			name:     "utf-16le utils.BOM",
			fileName: "utf16le.ts",
			raw:      append([]byte{0xFF, 0xFE}, encodeTestUTF16("const s = '日本😀';\n", binary.LittleEndian)...),
			want:     utils.BOM + "const s = '日本😀';\n",
		},
		{
			name:     "utf-16be utils.BOM",
			fileName: "utf16be.ts",
			raw:      append([]byte{0xFE, 0xFF}, encodeTestUTF16("const s = '日本';\n", binary.BigEndian)...),
			want:     utils.BOM + "const s = '日本';\n",
		},
		{
			name:     "unmarked",
			fileName: "clean.ts",
			raw:      []byte("const x = 1;\n"),
			want:     "const x = 1;\n",
		},
		{
			name:     "empty",
			fileName: "empty.ts",
			raw:      nil,
			want:     "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeTestFile(t, dir, tc.fileName, tc.raw)
			got, ok := ReadDiskFileWithBOM(path)
			if !ok || got != tc.want {
				t.Fatalf("ReadDiskFileWithBOM(%s) = (%q, %v), want (%q, true)", tc.name, got, ok, tc.want)
			}
		})
	}

	t.Run("missing file", func(t *testing.T) {
		t.Parallel()
		missing := tspath.NormalizePath(filepath.Join(dir, "missing.ts"))
		if got, ok := ReadDiskFileWithBOM(missing); ok || got != "" {
			t.Fatalf("ReadDiskFileWithBOM(missing) = (%q, %v), want (\"\", false)", got, ok)
		}
	})

	t.Run("directory", func(t *testing.T) {
		t.Parallel()
		if got, ok := ReadDiskFileWithBOM(tspath.NormalizePath(dir)); ok || got != "" {
			t.Fatalf("ReadDiskFileWithBOM(dir) = (%q, %v), want (\"\", false)", got, ok)
		}
	})

	t.Run("non-absolute path panics", func(t *testing.T) {
		t.Parallel()
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("ReadDiskFileWithBOM on relative path did not panic")
			}
		}()
		ReadDiskFileWithBOM("relative/file.ts")
	})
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
	diskPath := writeTestFile(t, dir, "disk.ts", []byte("export const x = 1;\n"))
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

func TestBOMTrackingDiskFSConcurrentShardedReadsAndInvalidation(t *testing.T) {
	t.Parallel()

	const fileCount = 256
	type fileSpec struct {
		path    tspath.RootedFilePath
		raw     []byte
		want    string
		wantBOM bool
	}
	specs := make([]fileSpec, fileCount)
	rawByRest := make(map[string][]byte, fileCount)
	for i := range fileCount {
		rest := fmt.Sprintf("repo/pkg-%02d/file-%03d.ts", i%16, i)
		path := tspath.RootedFilePathFromAbsolute("/" + rest)
		body := fmt.Sprintf("export const v = %d;\n", i)
		var raw []byte
		var wantBOM bool
		switch i % 16 {
		case 0:
			raw = []byte(utils.BOM + body)
			wantBOM = true
		case 1:
			raw = append([]byte{0xFF, 0xFE}, encodeTestUTF16(body, binary.LittleEndian)...)
			wantBOM = true
		case 2:
			raw = append([]byte{0xFE, 0xFF}, encodeTestUTF16(body, binary.BigEndian)...)
			wantBOM = true
		default:
			raw = []byte(body)
			wantBOM = false
		}
		specs[i] = fileSpec{path: path, raw: raw, want: body, wantBOM: wantBOM}
		rawByRest[rest] = raw
	}

	fallback := &countingBOMSource{
		FS: osvfs.FS(),
		fallbackFn: func(path string) (bool, error) {
			return false, os.ErrNotExist
		},
	}
	tracker := newBOMTrackingDiskFS(fallback, func(_ string, rest string) ([]byte, error) {
		raw, ok := rawByRest[rest]
		if !ok {
			return nil, os.ErrNotExist
		}
		return raw, nil
	})

	// Phase 1: parallel cold & repeated reads across all shards with zero
	// fallback opens on every read file (both BOM and non-BOM).
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for round := range 4 {
				for i := worker; i < fileCount; i += 16 {
					spec := specs[(i+round*7)%fileCount]
					text, ok := tracker.ReadFile(spec.path)
					if !ok || text != spec.want {
						t.Errorf("ReadFile(%q) = (%q, %v), want (%q, true)", spec.path, text, ok, spec.want)
						return
					}
					gotBOM, err := utils.ReadSourceBOM(tracker, spec.path.AsString())
					if err != nil || gotBOM != spec.wantBOM {
						t.Errorf("ReadSourceBOM(%q) = (%v, %v), want (%v, nil)", spec.path, gotBOM, err, spec.wantBOM)
						return
					}
				}
				// Missing file reads must not poison any shard.
				if _, ok := tracker.ReadFile("/repo/missing-file.ts"); ok {
					t.Error("ReadFile succeeded for missing file")
					return
				}
			}
		}(g)
	}
	wg.Wait()

	if opens := fallback.calls.Load(); opens != 0 {
		t.Fatalf("fallback opens after sharded ReadFile = %d, want 0", opens)
	}

	// Phase 2: concurrent reads racing with generation invalidation.
	fallback.fallbackFn = func(path string) (bool, error) {
		for _, spec := range specs {
			if spec.path.AsString() == path {
				return spec.wantBOM, nil
			}
		}
		return false, nil
	}
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for round := range 20 {
				spec := specs[(worker*19+round)%fileCount]
				if _, ok := tracker.ReadFile(spec.path); !ok {
					t.Errorf("ReadFile(%q) failed", spec.path)
					return
				}
				gotBOM, err := utils.ReadSourceBOM(tracker, spec.path.AsString())
				if err != nil || gotBOM != spec.wantBOM {
					t.Errorf("concurrent ReadSourceBOM(%q) = (%v, %v), want (%v, nil)", spec.path, gotBOM, err, spec.wantBOM)
					return
				}
			}
		}(g)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 30 {
			tracker.InvalidateSourceFS(false)
			runtime.Gosched()
		}
	}()
	wg.Wait()
}

func TestBOMTrackingDiskFSChangedBOMDoesNotRetainCallerBuffer(t *testing.T) {
	path := writeTestFile(t, t.TempDir(), "app.ts", []byte("export {};"))
	fs := NewDiskFSWithBOM()
	readFromLargeBuffer := func() weak.Pointer[byte] {
		backing := path + strings.Repeat(" ", (1<<20)-len(path))
		if text, ok := fs.ReadFile(tspath.RootedFilePathFromAbsolute(backing[:len(path)])); !ok || text != "export {};" {
			t.Fatalf("ReadFile(%q) = (%q, %v), want (%q, true)", path, text, ok, "export {};")
		}
		return weak.Make(unsafe.StringData(backing))
	}
	waitCollected := func(label string, ptr weak.Pointer[byte]) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for ptr.Value() != nil {
			if time.Now().After(deadline) {
				t.Fatalf("%s retained caller 1 MiB backing buffer while tracker is live", label)
			}
			runtime.GC()
			runtime.Gosched()
		}
	}

	cold := readFromLargeBuffer()
	waitCollected("cold read", cold)

	unchanged := readFromLargeBuffer()
	waitCollected("unchanged read", unchanged)

	// External write adds a BOM within the same tracker generation.
	if err := os.WriteFile(path, []byte(utils.BOM+"export {};"), 0o644); err != nil {
		t.Fatal(err)
	}
	changedToBOM := readFromLargeBuffer()
	waitCollected("changed read (clean -> BOM)", changedToBOM)
	if hasBOM, err := utils.ReadSourceBOM(fs, path); err != nil || !hasBOM {
		t.Fatalf("ReadSourceBOM after adding BOM = (%v, %v), want (true, nil)", hasBOM, err)
	}

	// External write removes the BOM within the same tracker generation.
	if err := os.WriteFile(path, []byte("export {};"), 0o644); err != nil {
		t.Fatal(err)
	}
	changedToClean := readFromLargeBuffer()
	waitCollected("changed read (BOM -> clean)", changedToClean)
	if hasBOM, err := utils.ReadSourceBOM(fs, path); err != nil || hasBOM {
		t.Fatalf("ReadSourceBOM after removing BOM = (%v, %v), want (false, nil)", hasBOM, err)
	}

	runtime.KeepAlive(fs)

	// Unchanged-value fast path must stay zero-alloc.
	var gen bomGeneration
	gen.store(path, true)
	if allocs := testing.AllocsPerRun(100, func() {
		gen.store(path, true)
	}); allocs != 0 {
		t.Fatalf("unchanged bomGeneration.store allocated %v times per run, want 0", allocs)
	}
}

type statCountingTestFS struct {
	vfs.FS
	statCalls       atomic.Int64
	fileExistsCalls atomic.Int64
	dirExistsCalls  atomic.Int64
}

func (f *statCountingTestFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	f.statCalls.Add(1)
	return f.FS.Stat(path)
}

func (f *statCountingTestFS) FileExists(path tspath.RootedFilePath) bool {
	f.fileExistsCalls.Add(1)
	return f.FS.FileExists(path)
}

func (f *statCountingTestFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	f.dirExistsCalls.Add(1)
	return f.FS.DirectoryExists(path)
}

func TestCachedBOMSourceFSUnifiedStatParityAndCaching(t *testing.T) {
	t.Parallel()

	t.Run("osvfs parity for files directories symlinks and errors", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		regFile := writeTestFile(t, dir, "regular.ts", []byte("export const a = 1;\n"))
		subDir := tspath.NormalizePath(filepath.Join(dir, "subdir"))
		if err := os.MkdirAll(subDir, 0o755); err != nil {
			t.Fatalf("mkdir subdir: %v", err)
		}
		missing := tspath.NormalizePath(filepath.Join(dir, "does-not-exist.ts"))

		candidates := []struct {
			name string
			path string
		}{
			{"regular file", regFile},
			{"directory", subDir},
			{"missing", missing},
		}

		linkToFile := tspath.NormalizePath(filepath.Join(dir, "link-file.ts"))
		if err := os.Symlink(regFile, linkToFile); err == nil {
			candidates = append(candidates, struct{ name, path string }{"symlink to file", linkToFile})
			chainToFile := tspath.NormalizePath(filepath.Join(dir, "chain-file.ts"))
			if err := os.Symlink(linkToFile, chainToFile); err == nil {
				candidates = append(candidates, struct{ name, path string }{"chained symlink to file", chainToFile})
			}
		}
		linkToDir := tspath.NormalizePath(filepath.Join(dir, "link-dir"))
		if err := os.Symlink(subDir, linkToDir); err == nil {
			candidates = append(candidates, struct{ name, path string }{"symlink to dir", linkToDir})
		}
		brokenLink := tspath.NormalizePath(filepath.Join(dir, "broken-link.ts"))
		if err := os.Symlink(missing, brokenLink); err == nil {
			candidates = append(candidates, struct{ name, path string }{"broken symlink", brokenLink})
		}

		// Permission-denied child check on non-root Unix.
		if runtime.GOOS != "windows" && os.Geteuid() != 0 {
			lockedDir := filepath.Join(dir, "locked")
			if err := os.MkdirAll(lockedDir, 0o755); err != nil {
				t.Fatalf("mkdir locked: %v", err)
			}
			lockedChild := writeTestFile(t, lockedDir, "secret.ts", []byte("export {};\n"))
			if err := os.Chmod(lockedDir, 0o000); err == nil {
				t.Cleanup(func() { _ = os.Chmod(lockedDir, 0o755) })
				candidates = append(candidates, struct{ name, path string }{"permission denied child", lockedChild})
			}
		}

		baseline := osvfs.FS()
		// Exercise every query order on fresh cached instances so the first
		// method populates the unified stat cache and the other two reuse it.
		orders := [][]string{
			{"stat", "file", "dir"},
			{"file", "dir", "stat"},
			{"dir", "file", "stat"},
		}
		for _, order := range orders {
			for _, makeCached := range []struct {
				label string
				fs    vfs.FS
			}{
				{"NewCachedDiskFS", NewCachedDiskFS()},
				{"CachedFS(osvfs)", CachedFS(osvfs.FS())},
			} {
				for _, tc := range candidates {
					p := tspath.RootedPathFromAbsolute(tc.path)
					wantStat := baseline.Stat(p)
					wantFile := baseline.FileExists(tspath.RootedFilePathFromPath(p))
					wantDir := baseline.DirectoryExists(tspath.RootedDirectoryPathFromPath(p))

					var gotStat vfs.FileInfo
					var gotFile, gotDir bool
					for _, op := range order {
						switch op {
						case "stat":
							gotStat = makeCached.fs.Stat(p)
						case "file":
							gotFile = makeCached.fs.FileExists(tspath.RootedFilePathFromPath(p))
						case "dir":
							gotDir = makeCached.fs.DirectoryExists(tspath.RootedDirectoryPathFromPath(p))
						}
					}
					if gotFile != wantFile || gotDir != wantDir || (gotStat != nil) != (wantStat != nil) {
						t.Fatalf("%s order=%v %s: got (stat=%v file=%v dir=%v), want (stat=%v file=%v dir=%v)",
							makeCached.label, order, tc.name, gotStat != nil, gotFile, gotDir, wantStat != nil, wantFile, wantDir)
					}
					if gotStat != nil && (gotStat.IsDir() != wantStat.IsDir() || gotStat.Size() != wantStat.Size()) {
						t.Fatalf("%s order=%v %s: Stat mismatch got=(dir=%v size=%d) want=(dir=%v size=%d)",
							makeCached.label, order, tc.name, gotStat.IsDir(), gotStat.Size(), wantStat.IsDir(), wantStat.Size())
					}
				}
			}
		}
	})

	t.Run("single Stat call serves Stat FileExists and DirectoryExists", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		filePath := writeTestFile(t, dir, "a.ts", []byte("export const a = 1;\n"))
		subDir := tspath.NormalizePath(filepath.Join(dir, "sub"))
		if err := os.MkdirAll(subDir, 0o755); err != nil {
			t.Fatalf("mkdir sub: %v", err)
		}
		missingPath := tspath.NormalizePath(filepath.Join(dir, "missing.ts"))

		spy := &statCountingTestFS{FS: osvfs.FS()}
		cached := &cachedBOMSourceFS{FS: spy, unifyStat: true}
		cached.reset(false)

		for _, tc := range []struct {
			path     string
			wantFile bool
			wantDir  bool
		}{
			{filePath, true, false},
			{subDir, false, true},
			{missingPath, false, false},
		} {
			p := tspath.RootedPathFromAbsolute(tc.path)
			before := spy.statCalls.Load()
			gotDir := cached.DirectoryExists(tspath.RootedDirectoryPathFromPath(p))
			gotFile := cached.FileExists(tspath.RootedFilePathFromPath(p))
			gotStat := cached.Stat(p)
			if gotFile != tc.wantFile || gotDir != tc.wantDir || (gotStat != nil) != (tc.wantFile || tc.wantDir) {
				t.Fatalf("%s: got (file=%v dir=%v stat=%v), want (file=%v dir=%v)",
					tc.path, gotFile, gotDir, gotStat != nil, tc.wantFile, tc.wantDir)
			}
			if delta := spy.statCalls.Load() - before; delta != 1 {
				t.Fatalf("%s: Stat calls = %d, want 1 across DirectoryExists+FileExists+Stat", tc.path, delta)
			}
		}
		if spy.fileExistsCalls.Load() != 0 || spy.dirExistsCalls.Load() != 0 {
			t.Fatalf("unexpected direct exists calls: file=%d dir=%d, want 0",
				spy.fileExistsCalls.Load(), spy.dirExistsCalls.Load())
		}

		// Non-OS custom wrappers passed to CachedFS keep distinct delegation.
		customCached := CachedFS(spy)
		_ = customCached.FileExists(tspath.RootedFilePathFromAbsolute(filePath))
		if spy.fileExistsCalls.Load() != 1 {
			t.Fatalf("custom CachedFS wrapper FileExists calls = %d, want 1", spy.fileExistsCalls.Load())
		}

		// Mutation resets the unified stat cache.
		if err := cached.WriteFile(tspath.RootedFilePathFromAbsolute(missingPath), "export {};\n"); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if !cached.FileExists(tspath.RootedFilePathFromAbsolute(missingPath)) {
			t.Fatal("FileExists after WriteFile = false, want true")
		}
		if err := cached.Remove(tspath.RootedPathFromAbsolute(missingPath)); err != nil {
			t.Fatalf("Remove: %v", err)
		}
		if cached.FileExists(tspath.RootedFilePathFromAbsolute(missingPath)) {
			t.Fatal("FileExists after Remove = true, want false")
		}
	})

	t.Run("concurrent unified stat and invalidation", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		filePath := tspath.RootedPathFromAbsolute(writeTestFile(t, dir, "concurrent.ts", []byte("export {};\n")))
		dirPath := tspath.RootedDirectoryPathFromAbsolute(tspath.NormalizePath(dir))
		missingPath := tspath.RootedPathFromAbsolute(tspath.ResolvePath(tspath.NormalizePath(dir), "missing.ts"))

		fsys := NewCachedDiskFS()
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 30 {
					if !fsys.FileExists(tspath.RootedFilePathFromPath(filePath)) {
						t.Error("FileExists(filePath) = false, want true")
						return
					}
					if fsys.DirectoryExists(tspath.RootedDirectoryPathFromPath(filePath)) {
						t.Error("DirectoryExists(filePath) = true, want false")
						return
					}
					if fsys.Stat(filePath) == nil {
						t.Error("Stat(filePath) = nil, want non-nil")
						return
					}
					if !fsys.DirectoryExists(dirPath) || fsys.FileExists(tspath.RootedFilePathFromPath(dirPath.AsPath())) {
						t.Error("dirPath classification mismatch")
						return
					}
					if fsys.FileExists(tspath.RootedFilePathFromPath(missingPath)) || fsys.Stat(missingPath) != nil {
						t.Error("missingPath unexpectedly existed")
						return
					}
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				InvalidateSourceFS(fsys, false)
				runtime.Gosched()
			}
		}()
		wg.Wait()
	})
}
