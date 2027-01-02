// cspell:ignore usetesting readattr
package projectfs

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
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
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/sourcebom"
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
	markedOnDisk := writeTestFile(t, dir, "marked.ts", []byte(sourcebom.BOM+"let a = 1;\n"))
	cleanOnDisk := writeTestFile(t, dir, "clean.ts", []byte("let a = 1;\n"))

	fs := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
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
		base := newMemoryReadFS(nil)
		base.realPaths[alias] = "C:/Physical/source.ts"
		files := map[string]string{canonical: sourcebom.BOM + "let value = 1;"}
		overlay := hostfs.NewOverlayVFS(base, files)
		if !sourcebom.SourceHasBOM(overlay, alias) {
			t.Fatal("realpath drive spelling lost the overlay sourcebom.BOM")
		}
		if text, ok := overlay.ReadFile(alias); !ok || text != "let value = 1;" {
			t.Fatalf("realpath drive spelling lost the overlay text: %q, %v", text, ok)
		}
		files[canonical] = "let value = 20;"
		info := overlay.Stat(alias)
		if sourcebom.SourceHasBOM(overlay, alias) || info == nil || info.Size() != int64(len(files[canonical])) {
			t.Fatal("sourcebom.BOM and Stat did not observe the updated caller map")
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

	overlay, ok := hostfs.NewOverlayVFS(base, map[string]string{
		canonical: "export const virtual = 1;",
	}).(*hostfs.OverlayVFS)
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
	inner := hostfs.NewOverlayVFS(base, map[string]string{overlayPath: sourcebom.BOM + "x;"})
	overlay := hostfs.NewOverlayVFS(inner, nil)
	if text, err := sourcebom.RestoreSourceBOM(overlay, path, "x;"); text != "" || !errors.Is(err, syscall.EMFILE) {
		t.Errorf("unavailable sourcebom.BOM returned (%q, %v)", text, err)
	}
	if text, err := sourcebom.RestoreSourceBOM(overlay, overlayPath, "x;"); text != sourcebom.BOM+"x;" || err != nil {
		t.Errorf("overlay sourcebom.BOM returned (%q, %v)", text, err)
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
	return sourcebom.ReadSourceBOM(f.FS, path)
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
			name:     "utf-8 sourcebom.BOM",
			fileName: "utf8-bom.ts",
			raw:      []byte(sourcebom.BOM + "#!/usr/bin/env node\nlet a = 1;\n"),
			wantText: "#!/usr/bin/env node\nlet a = 1;\n",
			wantBOM:  true,
		},
		{
			name:     "utf-8 sourcebom.BOM only",
			fileName: "utf8-bom-only.ts",
			raw:      []byte(sourcebom.BOM),
			wantText: "",
			wantBOM:  true,
		},
		{
			name:     "double utf-8 sourcebom.BOM",
			fileName: "double-bom.ts",
			raw:      []byte(sourcebom.BOM + sourcebom.BOM + "let a = 1;\n"),
			wantText: sourcebom.BOM + "let a = 1;\n",
			wantBOM:  true,
		},
		{
			name:     "utf-16le sourcebom.BOM",
			fileName: "utf16le.ts",
			raw:      append([]byte{0xFF, 0xFE}, encodeTestUTF16("const s = '日本😀';\n", binary.LittleEndian)...),
			wantText: "const s = '日本😀';\n",
			wantBOM:  true,
		},
		{
			name:     "utf-16le sourcebom.BOM only",
			fileName: "utf16le-only.ts",
			raw:      []byte{0xFF, 0xFE},
			wantText: "",
			wantBOM:  true,
		},
		{
			name:     "utf-16le sourcebom.BOM odd trailing byte",
			fileName: "utf16le-odd.ts",
			raw:      []byte{0xFF, 0xFE, 'a', 0x00, 'x'},
			wantText: "a",
			wantBOM:  true,
		},
		{
			name:     "utf-16be sourcebom.BOM",
			fileName: "utf16be.ts",
			raw:      append([]byte{0xFE, 0xFF}, encodeTestUTF16("const s = '日本';\n", binary.BigEndian)...),
			wantText: "const s = '日本';\n",
			wantBOM:  true,
		},
		{
			name:     "utf-16be sourcebom.BOM only",
			fileName: "utf16be-only.ts",
			raw:      []byte{0xFE, 0xFF},
			wantText: "",
			wantBOM:  true,
		},
		{
			name:     "no sourcebom.BOM",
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
			name:     "truncated utf-8 sourcebom.BOM",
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
		wantDiskBOM, wantDiskBOMErr := sourcebom.ReadSourceBOM(baselineFS, path)
		if !wantFileOK || wantDiskBOMErr != nil {
			t.Fatalf("%s: baseline osvfs failed: ok=%v err=%v", tc.name, wantFileOK, wantDiskBOMErr)
		}

		gotText, gotOK := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(path))
		if !gotOK || gotText != tc.wantText || gotText != wantFile {
			t.Fatalf("%s: ReadFile = (%q, %v), want (%q, true) and osvfs %q", tc.name, gotText, gotOK, tc.wantText, wantFile)
		}
		if tc.wantBOM != wantDiskBOM {
			t.Fatalf("%s: test expectation sourcebom.BOM=%v disagrees with osvfs sourcebom.BOM=%v", tc.name, tc.wantBOM, wantDiskBOM)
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
				flipped = []byte(sourcebom.BOM + "overwritten-with-bom")
			}
			if err := os.WriteFile(rec.path, flipped, 0o644); err != nil {
				t.Fatalf("overwrite %s: %v", rec.path, err)
			}
		}
	}

	for i, tc := range cases {
		rec := records[i]
		gotBOM, err := sourcebom.ReadSourceBOM(fsys, rec.path)
		if err != nil || gotBOM != tc.wantBOM {
			t.Errorf("%s: ReadSourceBOM = (%v, %v), want (%v, nil)", tc.name, gotBOM, err, tc.wantBOM)
		}
		if sourcebom.SourceHasBOM(fsys, rec.path) != tc.wantBOM {
			t.Errorf("%s: SourceHasBOM = %v, want %v", tc.name, !tc.wantBOM, tc.wantBOM)
		}
		wantRestore := rec.text
		if tc.wantBOM {
			wantRestore = sourcebom.BOM + rec.text
		}
		restored, err := sourcebom.RestoreSourceBOM(fsys, rec.path, rec.text)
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
	marked := writeTestFile(t, dir, "marked.ts", []byte(sourcebom.BOM+"let x = 1;\n"))
	clean := writeTestFile(t, dir, "clean.ts", []byte("let x = 1;\n"))
	missing := tspath.NormalizePath(filepath.Join(dir, "missing.ts"))

	fallback := &countingBOMSource{FS: osvfs.FS()}
	fsys := BundledFS(CachedFS(newBOMTrackingDiskFS(fallback, nil)))

	// Unread files fall back to disk probing.
	if has, err := sourcebom.ReadSourceBOM(fsys, marked); !has || err != nil {
		t.Fatalf("unread marked file = (%v, %v), want (true, nil)", has, err)
	}
	if has, err := sourcebom.ReadSourceBOM(fsys, clean); has || err != nil {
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
	if has, err := sourcebom.ReadSourceBOM(fsys, missing); has || err != nil {
		t.Fatalf("missing ReadSourceBOM = (%v, %v), want (false, nil)", has, err)
	}
	if _, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(tspath.NormalizePath(dir))); ok {
		t.Fatal("ReadFile succeeded for directory")
	}

	// Underlying sourcebom.BOMSource errors must pass through BundledFS(CachedFS(tracker))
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

		// Unread path forwards underlying sourcebom.BOMSource error.
		if text, err := sourcebom.RestoreSourceBOM(wrapped, marked, "let x = 1;\n"); text != "" || !errors.Is(err, syscall.EMFILE) {
			t.Fatalf("unread RestoreSourceBOM = (%q, %v), want EMFILE", text, err)
		}

		// Failed initial ReadFile must not cache false and mask the error.
		failNext = true
		if _, ok := wrapped.ReadFile(tspath.RootedFilePathFromAbsolute(marked)); ok {
			t.Fatal("ReadFile unexpectedly succeeded while failing")
		}
		if text, err := sourcebom.RestoreSourceBOM(wrapped, marked, "let x = 1;\n"); text != "" || !errors.Is(err, syscall.EMFILE) {
			t.Fatalf("post-failure RestoreSourceBOM = (%q, %v), want EMFILE", text, err)
		}

		// Successful ReadFile caches sourcebom.BOM; a later failed ReadFile invalidates it.
		failNext = false
		if text, ok := wrapped.ReadFile(tspath.RootedFilePathFromAbsolute(marked)); !ok || text != "let x = 1;\n" {
			t.Fatalf("ReadFile = (%q, %v), want success", text, ok)
		}
		if text, err := sourcebom.RestoreSourceBOM(wrapped, marked, "let x = 1;\n"); text != sourcebom.BOM+"let x = 1;\n" || err != nil {
			t.Fatalf("cached RestoreSourceBOM = (%q, %v), want marked text", text, err)
		}

		failNext = true
		if _, ok := wrapped.ReadFile(tspath.RootedFilePathFromAbsolute(marked)); ok {
			t.Fatal("second ReadFile unexpectedly succeeded while failing")
		}
		if text, err := sourcebom.RestoreSourceBOM(wrapped, marked, "let x = 1;\n"); text != "" || !errors.Is(err, syscall.EMFILE) {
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
		if has, err := sourcebom.ReadSourceBOM(fsys, libFile); has || err != nil {
			t.Fatalf("bundled sourcebom.ReadSourceBOM(%q) = (%v, %v), want (false, nil)", libFile, has, err)
		}
	}

	if has, err := sourcebom.ReadSourceBOM(fsys, "/sentinel.ts"); has || !errors.Is(err, syscall.EMFILE) {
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
			beforeEntries := hostfs.VFSGetAccessibleEntriesWithCompleteness(disk, normDir)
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
			dirEntries := hostfs.VFSGetAccessibleEntriesWithCompleteness(disk, normDir)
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
	fileA := writeTestFile(t, dir, "a.ts", []byte(sourcebom.BOM+"var a = 1;\n"))
	fileB := writeTestFile(t, dir, "b.ts", []byte(sourcebom.BOM+"var b = 1;\n"))
	emptyFile := writeTestFile(t, dir, "empty.ts", nil)

	subDir := filepath.Join(dir, "nested")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	nestedFile := writeTestFile(t, subDir, "child.ts", []byte(sourcebom.BOM+"export {};\n"))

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
	if has, err := sourcebom.ReadSourceBOM(fsys, fileB); !has || err != nil || fallback.calls.Load() != 0 {
		t.Fatalf("sourcebom.ReadSourceBOM(fileB) after trailing-slash read = (%v, %v) calls=%d, want (true, nil) calls=0", has, err, fallback.calls.Load())
	}

	// WriteFile invalidates cached sourcebom.BOM in both directions.
	if _, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(fileA)); !ok {
		t.Fatal("ReadFile(fileA) failed")
	}
	if has, err := sourcebom.ReadSourceBOM(fsys, fileA); !has || err != nil {
		t.Fatalf("initial sourcebom.ReadSourceBOM(fileA) = (%v, %v), want (true, nil)", has, err)
	}
	if err := fsys.WriteFile(tspath.RootedFilePathFromAbsolute(fileA), "let a = 1;\n"); err != nil {
		t.Fatalf("WriteFile(fileA) unmarked: %v", err)
	}
	if has, err := sourcebom.ReadSourceBOM(fsys, fileA); has || err != nil {
		t.Fatalf("post-WriteFile unmarked sourcebom.ReadSourceBOM(fileA) = (%v, %v), want (false, nil)", has, err)
	}
	if err := fsys.WriteFile(tspath.RootedFilePathFromAbsolute(fileA), sourcebom.BOM+"let a = 1;\n"); err != nil {
		t.Fatalf("WriteFile(fileA) marked: %v", err)
	}
	if has, err := sourcebom.ReadSourceBOM(fsys, fileA); !has || err != nil {
		t.Fatalf("post-WriteFile marked sourcebom.ReadSourceBOM(fileA) = (%v, %v), want (true, nil)", has, err)
	}

	// AppendFile invalidates cached sourcebom.BOM (empty file gaining a sourcebom.BOM).
	if _, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(emptyFile)); !ok {
		t.Fatal("ReadFile(emptyFile) failed")
	}
	if has, err := sourcebom.ReadSourceBOM(fsys, emptyFile); has || err != nil {
		t.Fatalf("initial sourcebom.ReadSourceBOM(emptyFile) = (%v, %v), want (false, nil)", has, err)
	}
	if err := fsys.AppendFile(tspath.RootedFilePathFromAbsolute(emptyFile), sourcebom.BOM+"const x = 1;\n"); err != nil {
		t.Fatalf("AppendFile(emptyFile): %v", err)
	}
	if has, err := sourcebom.ReadSourceBOM(fsys, emptyFile); !has || err != nil {
		t.Fatalf("post-AppendFile sourcebom.ReadSourceBOM(emptyFile) = (%v, %v), want (true, nil)", has, err)
	}

	// Remove invalidates both direct files and descendants of a removed directory.
	if _, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(nestedFile)); !ok {
		t.Fatal("ReadFile(nestedFile) failed")
	}
	if has, err := sourcebom.ReadSourceBOM(fsys, nestedFile); !has || err != nil {
		t.Fatalf("initial sourcebom.ReadSourceBOM(nestedFile) = (%v, %v), want (true, nil)", has, err)
	}
	if err := fsys.Remove(tspath.RootedPathFromAbsolute(tspath.NormalizePath(subDir))); err != nil {
		t.Fatalf("Remove(subDir): %v", err)
	}
	if has, err := sourcebom.ReadSourceBOM(fsys, nestedFile); has || err != nil {
		t.Fatalf("post-Remove sourcebom.ReadSourceBOM(nestedFile) = (%v, %v), want (false, nil)", has, err)
	}

	// Multi-pass --fix: in-memory overlay supersedes pass 1's cached disk sourcebom.BOM
	// for edited files while preserving pass 1's snapshot for unedited siblings,
	// and a fresh generation observes newly written disk contents.
	gen1 := NewCachedDiskFS()
	if _, ok := gen1.ReadFile(tspath.RootedFilePathFromAbsolute(fileA)); !ok {
		t.Fatal("gen1 ReadFile(fileA) failed")
	}
	if _, ok := gen1.ReadFile(tspath.RootedFilePathFromAbsolute(fileB)); !ok {
		t.Fatal("gen1 ReadFile(fileB) failed")
	}

	pass2 := hostfs.NewOverlayVFS(gen1, map[string]string{
		fileA: "let a = 1;\n",
	})
	if has, err := sourcebom.ReadSourceBOM(pass2, fileA); has || err != nil {
		t.Fatalf("pass2 overlay sourcebom.ReadSourceBOM(fileA) = (%v, %v), want (false, nil)", has, err)
	}
	if has, err := sourcebom.ReadSourceBOM(pass2, fileB); !has || err != nil {
		t.Fatalf("pass2 sibling sourcebom.ReadSourceBOM(fileB) = (%v, %v), want (true, nil)", has, err)
	}

	if err := os.WriteFile(fileA, []byte("let a = 1;\n"), 0o644); err != nil {
		t.Fatalf("commit fileA: %v", err)
	}
	gen2 := NewCachedDiskFS()
	if text, ok := gen2.ReadFile(tspath.RootedFilePathFromAbsolute(fileA)); !ok || text != "let a = 1;\n" {
		t.Fatalf("gen2 ReadFile(fileA) = (%q, %v), want unmarked committed text", text, ok)
	}
	if has, err := sourcebom.ReadSourceBOM(gen2, fileA); has || err != nil {
		t.Fatalf("gen2 sourcebom.ReadSourceBOM(fileA) = (%v, %v), want (false, nil)", has, err)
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
				return []byte(sourcebom.BOM + "export const x = 1;\n"), nil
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
			if has, err := sourcebom.ReadSourceBOM(fsys, query); !has || err != nil {
				t.Errorf("sourcebom.ReadSourceBOM(%q) = (%v, %v), want (true, nil)", query, has, err)
			}
		}
		if opens := fallback.calls.Load(); opens != 0 {
			t.Fatalf("same-case Windows path fallback opens = %d, want 0", opens)
		}

		// Alternate directory/file casing safely misses the exact-case cache and
		// falls back to the underlying FS instead of colliding with distinct-case
		// siblings.
		if has, err := sourcebom.ReadSourceBOM(fsys, `c:/repo/src/file.ts`); !has || err != nil {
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
					return []byte(sourcebom.BOM + "export const upper = 1;\n"), nil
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

		if has, err := sourcebom.ReadSourceBOM(fsys, upperPath); !has || err != nil {
			t.Fatalf("sourcebom.ReadSourceBOM(%q) = (%v, %v), want (true, nil)", upperPath, has, err)
		}
		if has, err := sourcebom.ReadSourceBOM(fsys, lowerPath); has || err != nil {
			t.Fatalf("sourcebom.ReadSourceBOM(%q) = (%v, %v), want (false, nil)", lowerPath, has, err)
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
				return []byte(sourcebom.BOM + "export const x = 1;\n"), nil
			},
		)
		fsys := BundledFS(CachedFS(tracker))

		if text, ok := fsys.ReadFile("/Repo/File.ts"); !ok || text != "export const x = 1;\n" {
			t.Fatalf("ReadFile POSIX path = (%q, %v)", text, ok)
		}
		if has, err := sourcebom.ReadSourceBOM(fsys, "/Repo/File.ts"); !has || err != nil {
			t.Fatalf("exact case ReadSourceBOM = (%v, %v), want (true, nil)", has, err)
		}
		if fallback.calls.Load() != 0 {
			t.Fatalf("exact case fallback opens = %d, want 0", fallback.calls.Load())
		}
		if has, err := sourcebom.ReadSourceBOM(fsys, "/Repo/file.ts"); has || err != nil {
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
			content = sourcebom.BOM + content
		}
		paths[i] = writeTestFile(t, dir, "file-"+string(rune('a'+i))+".ts", []byte(content))
	}
	mutablePath := writeTestFile(t, dir, "mutable.ts", []byte(sourcebom.BOM+"export const m = 1;\n"))

	fsys := NewCachedDiskFS()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for round := range 20 {
			content := "export const m = 1;\n"
			if round%2 == 0 {
				content = sourcebom.BOM + content
			}
			_ = fsys.WriteFile(tspath.RootedFilePathFromAbsolute(mutablePath), content)
			_, _ = fsys.ReadFile(tspath.RootedFilePathFromAbsolute(mutablePath))
			_, _ = sourcebom.ReadSourceBOM(fsys, mutablePath)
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
				gotBOM, err := sourcebom.ReadSourceBOM(fsys, path)
				if err != nil || gotBOM != wantBOM {
					t.Errorf("worker %d sourcebom.ReadSourceBOM(%s) = (%v, %v), want (%v, nil)", worker, path, gotBOM, err, wantBOM)
					return
				}
				wantText := text
				if wantBOM {
					wantText = sourcebom.BOM + text
				}
				if restored, err := sourcebom.RestoreSourceBOM(fsys, path, text); err != nil || restored != wantText {
					t.Errorf("worker %d sourcebom.RestoreSourceBOM(%s) = (%q, %v), want (%q, nil)", worker, path, restored, err, wantText)
					return
				}
				_, _ = sourcebom.ReadSourceBOM(fsys, mutablePath)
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
		path := writeTestFile(t, dir, "race.ts", []byte(sourcebom.BOM+"let a = 1;\n"))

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
		if has, err := sourcebom.ReadSourceBOM(tracker, path); has || err != nil {
			t.Fatalf("ReadSourceBOM after concurrent WriteFile = (%v, %v), want (false, nil)", has, err)
		}
	})

	t.Run("Remove invalidates in-flight ReadFile", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		path := writeTestFile(t, dir, "removed.ts", []byte(sourcebom.BOM+"let a = 1;\n"))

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

		if has, err := sourcebom.ReadSourceBOM(tracker, path); has || err != nil {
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
		if err := tracker.WriteFile(tspath.RootedFilePathFromAbsolute(path), sourcebom.BOM+"let created = 1;\n"); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if text, ok := tracker.ReadFile(tspath.RootedFilePathFromAbsolute(path)); !ok || text != "let created = 1;\n" {
			t.Fatalf("newer ReadFile = (%q, %v), want success", text, ok)
		}
		close(releaseRead)
		if <-done {
			t.Fatal("stale ReadFile unexpectedly succeeded")
		}

		if has, err := sourcebom.ReadSourceBOM(tracker, path); !has || err != nil {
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
	realPath := writeTestFile(t, dir, "real.ts", []byte(sourcebom.BOM+"let a = 1;\n"))
	linkPath := tspath.NormalizePath(filepath.Join(dir, "link.ts"))
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	fsys := NewCachedDiskFS()
	if text, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(linkPath)); !ok || text != "let a = 1;\n" {
		t.Fatalf("ReadFile(linkPath) = (%q, %v), want (%q, true)", text, ok, "let a = 1;\n")
	}
	if has, err := sourcebom.ReadSourceBOM(fsys, linkPath); !has || err != nil {
		t.Fatalf("initial sourcebom.ReadSourceBOM(linkPath) = (%v, %v), want (true, nil)", has, err)
	}

	if err := fsys.WriteFile(tspath.RootedFilePathFromAbsolute(realPath), "let a = 2;\n"); err != nil {
		t.Fatalf("WriteFile(realPath): %v", err)
	}
	if has, err := sourcebom.ReadSourceBOM(fsys, linkPath); has || err != nil {
		t.Fatalf("post-WriteFile sourcebom.ReadSourceBOM(linkPath) = (%v, %v), want (false, nil)", has, err)
	}
}

func TestBOMTrackingDiskFSRelativeRemoveInvalidation(t *testing.T) {
	dir := t.TempDir()
	subDir := filepath.Join(dir, "subdir")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir subdir: %v", err)
	}
	childPath := writeTestFile(t, subDir, "child.ts", []byte(sourcebom.BOM+"export const x = 1;\n"))

	t.Chdir(dir)

	fsys := NewCachedDiskFS()
	if text, ok := fsys.ReadFile(tspath.RootedFilePathFromAbsolute(childPath)); !ok || text != "export const x = 1;\n" {
		t.Fatalf("ReadFile(childPath) = (%q, %v), want success", text, ok)
	}
	if has, err := sourcebom.ReadSourceBOM(fsys, childPath); !has || err != nil {
		t.Fatalf("initial sourcebom.ReadSourceBOM(childPath) = (%v, %v), want (true, nil)", has, err)
	}

	if err := fsys.Remove("subdir"); err != nil {
		t.Fatalf("Remove(\"subdir\"): %v", err)
	}
	if has, err := sourcebom.ReadSourceBOM(fsys, childPath); has || err != nil {
		t.Fatalf("post-Remove sourcebom.ReadSourceBOM(childPath) = (%v, %v), want (false, nil)", has, err)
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
			name:     "utf-8 sourcebom.BOM",
			fileName: "utf8-bom.ts",
			raw:      []byte(sourcebom.BOM + "let a = 1;\n"),
			want:     sourcebom.BOM + "let a = 1;\n",
		},
		{
			name:     "utf-8 sourcebom.BOM only",
			fileName: "utf8-bom-only.ts",
			raw:      []byte(sourcebom.BOM),
			want:     sourcebom.BOM,
		},
		{
			name:     "double utf-8 sourcebom.BOM",
			fileName: "double-bom.ts",
			raw:      []byte(sourcebom.BOM + sourcebom.BOM + "let a = 1;\n"),
			want:     sourcebom.BOM + sourcebom.BOM + "let a = 1;\n",
		},
		{
			name:     "utf-16le sourcebom.BOM",
			fileName: "utf16le.ts",
			raw:      append([]byte{0xFF, 0xFE}, encodeTestUTF16("const s = '日本😀';\n", binary.LittleEndian)...),
			want:     sourcebom.BOM + "const s = '日本😀';\n",
		},
		{
			name:     "utf-16be sourcebom.BOM",
			fileName: "utf16be.ts",
			raw:      append([]byte{0xFE, 0xFF}, encodeTestUTF16("const s = '日本';\n", binary.BigEndian)...),
			want:     sourcebom.BOM + "const s = '日本';\n",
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
	overlay := hostfs.NewOverlayVFS(counter, files)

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
			raw = []byte(sourcebom.BOM + body)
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
					gotBOM, err := sourcebom.ReadSourceBOM(tracker, spec.path.AsString())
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
				gotBOM, err := sourcebom.ReadSourceBOM(tracker, spec.path.AsString())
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
	if err := os.WriteFile(path, []byte(sourcebom.BOM+"export {};"), 0o644); err != nil {
		t.Fatal(err)
	}
	changedToBOM := readFromLargeBuffer()
	waitCollected("changed read (clean -> BOM)", changedToBOM)
	if hasBOM, err := sourcebom.ReadSourceBOM(fs, path); err != nil || !hasBOM {
		t.Fatalf("ReadSourceBOM after adding BOM = (%v, %v), want (true, nil)", hasBOM, err)
	}

	// External write removes the BOM within the same tracker generation.
	if err := os.WriteFile(path, []byte("export {};"), 0o644); err != nil {
		t.Fatal(err)
	}
	changedToClean := readFromLargeBuffer()
	waitCollected("changed read (BOM -> clean)", changedToClean)
	if hasBOM, err := sourcebom.ReadSourceBOM(fs, path); err != nil || hasBOM {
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
				hostfs.InvalidateSourceFS(fsys, false)
				runtime.Gosched()
			}
		}()
		wg.Wait()
	})
}

type hierarchicalRealpathSpyFS struct {
	vfs.FS
	mu            sync.Mutex
	realpathPaths []string
	realpathCalls atomic.Int64
	entriesCalls  atomic.Int64
	nilSymlinks   bool
	realpathHook  func(tspath.RootedPath) tspath.RootedPath
}

func (f *hierarchicalRealpathSpyFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	f.realpathCalls.Add(1)
	f.mu.Lock()
	f.realpathPaths = append(f.realpathPaths, path.AsString())
	f.mu.Unlock()
	if f.realpathHook != nil {
		return f.realpathHook(path)
	}
	return f.FS.Realpath(path)
}

func (f *hierarchicalRealpathSpyFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	f.entriesCalls.Add(1)
	entries := f.FS.GetAccessibleEntries(path)
	if f.nilSymlinks {
		entries.Symlinks = nil
	}
	return entries
}

func (f *hierarchicalRealpathSpyFS) recordedRealpathCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.realpathPaths)
}

func TestCachedBOMSourceFSHierarchicalRealpathParityAndEdgeCases(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	normDir := tspath.NormalizePath(dir)
	targetDir := filepath.Join(dir, "target")
	nestedDir := filepath.Join(targetDir, "nested", "deep")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}

	regFile := writeTestFile(t, targetDir, "file.ts", []byte("export const a = 1;\n"))
	siblingFile := writeTestFile(t, targetDir, "sibling.ts", []byte("export const b = 2;\n"))
	deepFile := writeTestFile(t, nestedDir, "leaf.ts", []byte("export const c = 3;\n"))
	missingInTarget := tspath.ResolvePath(tspath.NormalizePath(targetDir), "does-not-exist.ts")

	// Non-ASCII filenames and directory.
	nfcFile := writeTestFile(t, targetDir, "caf\u00e9.ts", []byte("export const nfc = 1;\n"))
	nfdPath := tspath.ResolvePath(tspath.NormalizePath(targetDir), "cafe\u0301.ts")
	cjkFile := writeTestFile(t, targetDir, "\u6587\u4ef6.ts", []byte("export const cjk = 1;\n"))
	nonASCIIDir := filepath.Join(dir, "caf\u00e9dir")
	if err := os.MkdirAll(nonASCIIDir, 0o755); err != nil {
		t.Fatalf("mkdir nonASCIIDir: %v", err)
	}
	asciiUnderNonASCII := writeTestFile(t, nonASCIIDir, "ascii.ts", []byte("export const ok = 1;\n"))

	type candidate struct {
		name string
		path tspath.RootedPath
	}
	candidates := []candidate{
		{"root", tspath.RootedPath(normDir[:tspath.GetRootLength(normDir)])},
		{"regular file", tspath.RootedPath(regFile)},
		{"sibling file", tspath.RootedPath(siblingFile)},
		{"deep file", tspath.RootedPath(deepFile)},
		{"target dir", tspath.RootedPath(tspath.NormalizePath(targetDir))},
		{"missing file", tspath.RootedPath(missingInTarget)},
		{"ENOTDIR under file", tspath.RootedPath(regFile + "/child.ts")},
		{"uppercase leaf case", tspath.RootedPath(tspath.ResolvePath(tspath.NormalizePath(targetDir), "FILE.TS"))},
		{"uppercase dir case", tspath.RootedPath(tspath.ResolvePath(normDir, "TARGET/file.ts"))},
		{"NFC non-ASCII file", tspath.RootedPath(nfcFile)},
		{"NFD non-ASCII query", tspath.RootedPath(nfdPath)},
		{"CJK file", tspath.RootedPath(cjkFile)},
		{"ASCII under non-ASCII dir", tspath.RootedPath(asciiUnderNonASCII)},
		{"trailing slash", tspath.RootedPath(tspath.NormalizePath(targetDir) + "/")},
		{"dot segment", tspath.RootedPath(tspath.NormalizePath(targetDir) + "/./file.ts")},
		{"parent-dot segment", tspath.RootedPath(tspath.NormalizePath(targetDir) + "/nested/../file.ts")},
		{"double slash", tspath.RootedPath(tspath.NormalizePath(targetDir) + "//file.ts")},
		{"UNC network path", tspath.RootedPath("//server/share/file.ts")},
		{"NT object network path", tspath.RootedPath("/??/C:/file.ts")},
		{"bundled path", tspath.RootedPath("bundled:///lib.d.ts")},
	}

	// Hard link.
	hardLink := filepath.Join(targetDir, "hard.ts")
	if err := os.Link(filepath.Join(targetDir, "file.ts"), hardLink); err == nil {
		candidates = append(candidates, candidate{"hard link", tspath.RootedPath(tspath.NormalizePath(hardLink))})
	}

	// Symlinks: parent dir, leaf file, chained file, leaf dir, broken symlink.
	linkDir := filepath.Join(dir, "link-dir")
	if err := os.Symlink(targetDir, linkDir); err == nil {
		normLinkDir := tspath.NormalizePath(linkDir)
		candidates = append(candidates,
			candidate{"symlinked parent dir", tspath.RootedPath(normLinkDir)},
			candidate{"file under symlinked parent dir", tspath.RootedPath(normLinkDir + "/file.ts")},
			candidate{"sibling under symlinked parent dir", tspath.RootedPath(normLinkDir + "/sibling.ts")},
			candidate{"nested under symlinked parent dir", tspath.RootedPath(normLinkDir + "/nested/deep/leaf.ts")},
			candidate{"missing under symlinked parent dir", tspath.RootedPath(normLinkDir + "/missing.ts")},
			candidate{"ENOTDIR under symlinked parent dir", tspath.RootedPath(normLinkDir + "/file.ts/child.ts")},
			candidate{"uppercase leaf under symlinked parent dir", tspath.RootedPath(normLinkDir + "/FILE.TS")},
			candidate{"uppercase symlinked parent dir", tspath.RootedPath(normDir + "/LINK-DIR/file.ts")},
		)
	}
	linkFile := filepath.Join(targetDir, "link-file.ts")
	if err := os.Symlink(filepath.Join(targetDir, "file.ts"), linkFile); err == nil {
		candidates = append(candidates, candidate{"symlink leaf file", tspath.RootedPath(tspath.NormalizePath(linkFile))})
		chainFile := filepath.Join(targetDir, "chain-file.ts")
		if err := os.Symlink(linkFile, chainFile); err == nil {
			candidates = append(candidates, candidate{"chained symlink leaf file", tspath.RootedPath(tspath.NormalizePath(chainFile))})
		}
		if _, statErr := os.Lstat(linkDir); statErr == nil {
			candidates = append(candidates, candidate{"symlink leaf under symlinked parent", tspath.RootedPath(tspath.NormalizePath(linkDir) + "/link-file.ts")})
		}
	}
	linkSub := filepath.Join(targetDir, "link-sub")
	if err := os.Symlink(nestedDir, linkSub); err == nil {
		normLinkSub := tspath.NormalizePath(linkSub)
		candidates = append(candidates,
			candidate{"symlink leaf dir", tspath.RootedPath(normLinkSub)},
			candidate{"file under symlink leaf dir", tspath.RootedPath(normLinkSub + "/leaf.ts")},
		)
	}
	brokenLink := filepath.Join(targetDir, "broken.ts")
	if err := os.Symlink(filepath.Join(targetDir, "no-such-target.ts"), brokenLink); err == nil {
		candidates = append(candidates, candidate{"broken symlink", tspath.RootedPath(tspath.NormalizePath(brokenLink))})
		if _, statErr := os.Lstat(linkDir); statErr == nil {
			candidates = append(candidates, candidate{"broken symlink under symlinked parent", tspath.RootedPath(tspath.NormalizePath(linkDir) + "/broken.ts")})
		}
	}

	// Unix-only permission modes and non-regular socket entry under symlinked parent.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		lockedDir := filepath.Join(dir, "locked")
		if err := os.MkdirAll(lockedDir, 0o755); err == nil {
			lockedChild := writeTestFile(t, lockedDir, "secret.ts", []byte("export {};\n"))
			if err := os.Chmod(lockedDir, 0o000); err == nil {
				t.Cleanup(func() { _ = os.Chmod(lockedDir, 0o755) })
				candidates = append(candidates, candidate{"chmod 000 dir child", tspath.RootedPath(lockedChild)})
			}
		}
		execOnlyDir := filepath.Join(dir, "exec-only")
		if err := os.MkdirAll(execOnlyDir, 0o755); err == nil {
			execChild := writeTestFile(t, execOnlyDir, "visible.ts", []byte("export {};\n"))
			if err := os.Chmod(execOnlyDir, 0o111); err == nil {
				t.Cleanup(func() { _ = os.Chmod(execOnlyDir, 0o755) })
				candidates = append(candidates, candidate{"chmod 0111 dir child", tspath.RootedPath(execChild)})
			}
		}
	}
	if runtime.GOOS != "windows" {
		if sockParent, err := os.MkdirTemp("", "rslint-sock"); err == nil { //nolint:usetesting // Keep Unix socket path short for OS path length limits.
			t.Cleanup(func() { _ = os.RemoveAll(sockParent) })
			sockTarget := filepath.Join(sockParent, "t")
			sockLink := filepath.Join(sockParent, "l")
			if os.MkdirAll(sockTarget, 0o755) == nil && os.Symlink(sockTarget, sockLink) == nil {
				sockPath := filepath.Join(sockTarget, "s.sock")
				if ln, listenErr := net.Listen("unix", sockPath); listenErr == nil {
					t.Cleanup(func() { _ = ln.Close() })
					candidates = append(candidates, candidate{
						"unix socket under symlinked parent",
						tspath.RootedPath(tspath.NormalizePath(filepath.Join(sockLink, "s.sock"))),
					})
				}
			}
		}
	}

	baseline := osvfs.FS()
	for _, tc := range []struct {
		label string
		make  func() vfs.FS
	}{
		{"NewCachedDiskFS", NewCachedDiskFS},
		{"CachedFS(osvfs)", func() vfs.FS { return CachedFS(osvfs.FS()) }},
	} {
		t.Run(tc.label, func(t *testing.T) {
			t.Parallel()
			fsys := tc.make()
			// Cold pass then warm pass must both match osvfs.FS().Realpath exactly.
			for pass := range 2 {
				for _, c := range candidates {
					want := baseline.Realpath(c.path)
					got := fsys.Realpath(c.path)
					if got != want {
						t.Fatalf("pass=%d %s (%q): Realpath = %q, want %q", pass, c.name, c.path, got, want)
					}
				}
			}
		})
	}
}

func TestCachedBOMSourceFSHierarchicalRealpathCallCounts(t *testing.T) {
	t.Parallel()

	t.Run("canonical sibling leaf files reuse cached listings with zero leaf Realpath calls and never list cold dirs", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		baseline := osvfs.FS()
		canonDir := baseline.Realpath(tspath.RootedPath(tspath.NormalizePath(dir))).AsString()
		const fileCount = 20
		files := make([]tspath.RootedPath, fileCount)
		for i := range fileCount {
			writeTestFile(t, dir, fmt.Sprintf("f%02d.ts", i), []byte("export {};\n"))
			files[i] = tspath.RootedPath(fmt.Sprintf("%s/f%02d.ts", canonDir, i))
		}

		// Cold unlisted directory: Realpath stays strictly passive (0 GetAccessibleEntries calls)
		// and caches each resolved path directly.
		coldSpy := &hierarchicalRealpathSpyFS{FS: baseline}
		coldCached := &cachedBOMSourceFS{FS: coldSpy, unifyStat: true, hierarchicalRealpath: true}
		coldCached.reset(false)

		for _, p := range files {
			if got, want := coldCached.Realpath(p), baseline.Realpath(p); got != want {
				t.Fatalf("cold Realpath(%q) = %q, want %q", p, got, want)
			}
		}
		if got := coldSpy.entriesCalls.Load(); got != 0 {
			t.Fatalf("cold GetAccessibleEntries calls = %d, want 0", got)
		}
		if got := coldSpy.realpathCalls.Load(); got != fileCount {
			t.Fatalf("cold underlying Realpath calls = %d, want %d", got, fileCount)
		}
		// Warm pass makes 0 additional underlying calls.
		for _, p := range files {
			if got, want := coldCached.Realpath(p), baseline.Realpath(p); got != want {
				t.Fatalf("warm Realpath(%q) = %q, want %q", p, got, want)
			}
		}
		if got := coldSpy.realpathCalls.Load(); got != fileCount {
			t.Fatalf("warm underlying Realpath calls = %d, want %d", got, fileCount)
		}

		// Prewarmed canonical directory: 1 parent Realpath call, 0 leaf Realpath calls across all siblings.
		warmSpy := &hierarchicalRealpathSpyFS{FS: baseline}
		warmCached := &cachedBOMSourceFS{FS: warmSpy, unifyStat: true, hierarchicalRealpath: true}
		warmCached.reset(false)
		_ = warmCached.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(canonDir))
		for _, p := range files {
			if got, want := warmCached.Realpath(p), baseline.Realpath(p); got != want {
				t.Fatalf("prewarmed Realpath(%q) = %q, want %q", p, got, want)
			}
		}
		if recorded := warmSpy.recordedRealpathCalls(); len(recorded) != 1 || recorded[0] != canonDir {
			t.Fatalf("prewarmed underlying Realpath calls = %v, want single parent dir [%q]", recorded, canonDir)
		}
		if got := warmSpy.entriesCalls.Load(); got != 1 {
			t.Fatalf("prewarmed GetAccessibleEntries calls = %d, want 1", got)
		}
	})

	t.Run("pre-walked nested canonical tree resolves subdirectories and leaves with one root Realpath", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		baseline := osvfs.FS()
		canonRoot := baseline.Realpath(tspath.RootedPath(tspath.NormalizePath(root))).AsString()
		deepDir := filepath.Join(root, "a", "b", "c")
		if err := os.MkdirAll(deepDir, 0o755); err != nil {
			t.Fatalf("mkdir deep: %v", err)
		}
		writeTestFile(t, deepDir, "one.ts", []byte("export const a = 1;\n"))
		writeTestFile(t, deepDir, "two.ts", []byte("export const b = 2;\n"))
		leaf1 := tspath.RootedPath(canonRoot + "/a/b/c/one.ts")
		leaf2 := tspath.RootedPath(canonRoot + "/a/b/c/two.ts")

		spy := &hierarchicalRealpathSpyFS{FS: baseline}
		cached := &cachedBOMSourceFS{FS: spy, unifyStat: true, hierarchicalRealpath: true}
		cached.reset(false)

		// Pre-populate GetAccessibleEntries as discovery/globbing does.
		for _, d := range []string{
			canonRoot,
			canonRoot + "/a",
			canonRoot + "/a/b",
			canonRoot + "/a/b/c",
		} {
			_ = cached.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(d))
		}
		beforeEntries := spy.entriesCalls.Load()

		for _, p := range []tspath.RootedPath{leaf1, leaf2} {
			if got, want := cached.Realpath(p), baseline.Realpath(p); got != want {
				t.Fatalf("Realpath(%q) = %q, want %q", p, got, want)
			}
		}

		recorded := spy.recordedRealpathCalls()
		if len(recorded) != 1 || recorded[0] != canonRoot {
			t.Fatalf("underlying Realpath calls = %v, want only root [%q]", recorded, canonRoot)
		}
		if got := spy.entriesCalls.Load(); got != beforeEntries {
			t.Fatalf("unexpected extra GetAccessibleEntries calls: %d -> %d", beforeEntries, got)
		}
	})

	t.Run("symlinked parent dir skips entries enumeration and caches exact Realpath", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		target := filepath.Join(dir, "target")
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatalf("mkdir target: %v", err)
		}
		linkDir := filepath.Join(dir, "link")
		if err := os.Symlink(target, linkDir); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		const fileCount = 10
		for i := range fileCount {
			writeTestFile(t, target, fmt.Sprintf("m%02d.ts", i), []byte("export {};\n"))
		}
		leafLink := filepath.Join(target, "alias.ts")
		if err := os.Symlink(filepath.Join(target, "m00.ts"), leafLink); err != nil {
			t.Skipf("file symlink unavailable: %v", err)
		}

		spy := &hierarchicalRealpathSpyFS{FS: osvfs.FS()}
		cached := &cachedBOMSourceFS{FS: spy, unifyStat: true, hierarchicalRealpath: true}
		cached.reset(false)

		baseline := osvfs.FS()
		normLinkDir := tspath.NormalizePath(linkDir)
		for i := range fileCount {
			p := tspath.RootedPath(fmt.Sprintf("%s/m%02d.ts", normLinkDir, i))
			if got, want := cached.Realpath(p), baseline.Realpath(p); got != want {
				t.Fatalf("Realpath(%q) = %q, want %q", p, got, want)
			}
		}
		aliasPath := tspath.RootedPath(normLinkDir + "/alias.ts")
		wantAlias := baseline.Realpath(aliasPath)
		if got := cached.Realpath(aliasPath); got != wantAlias {
			t.Fatalf("Realpath(alias) = %q, want %q", got, wantAlias)
		}
		// Non-canonical parent must never be enumerated via GetAccessibleEntries.
		if got := spy.entriesCalls.Load(); got != 0 {
			t.Fatalf("GetAccessibleEntries calls for symlinked parent = %d, want 0", got)
		}
		callsAfterCold := spy.realpathCalls.Load()
		// Warm queries hit the path cache with zero underlying calls.
		for i := range fileCount {
			p := tspath.RootedPath(fmt.Sprintf("%s/m%02d.ts", normLinkDir, i))
			if got, want := cached.Realpath(p), baseline.Realpath(p); got != want {
				t.Fatalf("warm Realpath(%q) = %q, want %q", p, got, want)
			}
		}
		if got := cached.Realpath(aliasPath); got != wantAlias {
			t.Fatalf("warm Realpath(alias) = %q, want %q", got, wantAlias)
		}
		if got := spy.realpathCalls.Load(); got != callsAfterCold {
			t.Fatalf("warm Realpath calls increased: %d -> %d", callsAfterCold, got)
		}
	})

	t.Run("custom VFS and nil Symlinks fall back directly without entries shortcut", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		baseline := osvfs.FS()
		canonDir := baseline.Realpath(tspath.RootedPath(tspath.NormalizePath(dir))).AsString()
		writeTestFile(t, dir, "a.ts", []byte("export {};\n"))
		writeTestFile(t, dir, "b.ts", []byte("export {};\n"))
		p1 := tspath.RootedPath(canonDir + "/a.ts")
		p2 := tspath.RootedPath(canonDir + "/b.ts")

		// Non-OS wrapper via CachedFS(spy) keeps hierarchicalRealpath disabled.
		customSpy := &hierarchicalRealpathSpyFS{FS: baseline}
		customCached := CachedFS(customSpy)
		_ = customCached.Realpath(p1)
		_ = customCached.Realpath(p2)
		if got := customSpy.realpathCalls.Load(); got != 2 {
			t.Fatalf("CachedFS(customSpy) Realpath calls = %d, want 2", got)
		}
		if got := customSpy.entriesCalls.Load(); got != 0 {
			t.Fatalf("CachedFS(customSpy) GetAccessibleEntries calls = %d, want 0", got)
		}

		// Nil Symlinks map disables the entries fast path even when entries are prewarmed.
		nilSymSpy := &hierarchicalRealpathSpyFS{FS: baseline, nilSymlinks: true}
		nilSymCached := &cachedBOMSourceFS{FS: nilSymSpy, unifyStat: true, hierarchicalRealpath: true}
		nilSymCached.reset(false)
		_ = nilSymCached.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(canonDir))
		_ = nilSymCached.Realpath(p1)
		_ = nilSymCached.Realpath(p2)
		// Both p1 and p2 fall back directly to underlying Realpath because Symlinks == nil.
		if got := nilSymSpy.realpathCalls.Load(); got != 2 {
			t.Fatalf("nil-Symlinks Realpath calls = %d, want 2", got)
		}
	})
}

func TestCachedBOMSourceFSRealpathConcurrencyInvalidationAndBufferSafety(t *testing.T) {
	t.Parallel()

	t.Run("concurrent queries race cleanly with invalidation", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		files := make([]tspath.RootedPath, 16)
		for i := range files {
			files[i] = tspath.RootedPath(writeTestFile(t, dir, fmt.Sprintf("c%02d.ts", i), []byte("export {};\n")))
		}
		missing := tspath.RootedPath(tspath.ResolvePath(tspath.NormalizePath(dir), "missing.ts"))
		baseline := osvfs.FS()
		wantFiles := make([]tspath.RootedPath, len(files))
		for i, p := range files {
			wantFiles[i] = baseline.Realpath(p)
		}

		fsys := NewCachedDiskFS()
		var wg sync.WaitGroup
		for worker := range 8 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for round := range 25 {
					idx := (id + round) % len(files)
					if got := fsys.Realpath(files[idx]); got != wantFiles[idx] {
						t.Errorf("Realpath(%q) = %q, want %q", files[idx], got, wantFiles[idx])
						return
					}
					if got := fsys.Realpath(missing); got != missing {
						t.Errorf("Realpath(missing) = %q, want %q", got, missing)
						return
					}
				}
			}(worker)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 20 {
				hostfs.InvalidateSourceFS(fsys, i%2 == 0)
				runtime.Gosched()
			}
		}()
		wg.Wait()
	})

	t.Run("Chtimes pins Realpath while WriteFile invalidates it", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		v1 := filepath.Join(dir, "v1")
		v2 := filepath.Join(dir, "v2")
		if err := os.MkdirAll(v1, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(v2, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, v1, "a.ts", []byte("export const v = 1;\n"))
		writeTestFile(t, v2, "a.ts", []byte("export const v = 2;\n"))
		marker := tspath.RootedPath(writeTestFile(t, dir, "marker.ts", []byte("export {};\n")))

		linkDir := filepath.Join(dir, "current")
		if err := os.Symlink(v1, linkDir); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}

		fsys := NewCachedDiskFS()
		linkFile := tspath.RootedPath(tspath.NormalizePath(filepath.Join(linkDir, "a.ts")))
		wantV1 := osvfs.FS().Realpath(tspath.RootedPath(tspath.NormalizePath(filepath.Join(v1, "a.ts"))))
		wantV2 := osvfs.FS().Realpath(tspath.RootedPath(tspath.NormalizePath(filepath.Join(v2, "a.ts"))))

		if got := fsys.Realpath(linkFile); got != wantV1 {
			t.Fatalf("initial Realpath = %q, want %q", got, wantV1)
		}

		// Redirect symlink from v1 to v2 externally.
		if err := os.Remove(linkDir); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(v2, linkDir); err != nil {
			t.Fatal(err)
		}

		// Chtimes (timestampsOnly=true) keeps Realpath pinned.
		now := time.Now()
		if err := fsys.Chtimes(marker, now, now); err != nil {
			t.Fatal(err)
		}
		if got := fsys.Realpath(linkFile); got != wantV1 {
			t.Fatalf("Realpath after Chtimes = %q, want pinned %q", got, wantV1)
		}

		// WriteFile (timestampsOnly=false) invalidates Realpath.
		if err := fsys.WriteFile(tspath.RootedFilePathFromPath(marker), "export const m = 2;\n"); err != nil {
			t.Fatal(err)
		}
		if got := fsys.Realpath(linkFile); got != wantV2 {
			t.Fatalf("Realpath after WriteFile = %q, want %q", got, wantV2)
		}
	})

	t.Run("panic in underlying Realpath releases failed flight for retry", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		filePath := tspath.RootedPath(writeTestFile(t, dir, "retry.ts", []byte("export {};\n")))
		var calls atomic.Int32
		spy := &hierarchicalRealpathSpyFS{
			FS: osvfs.FS(),
			realpathHook: func(p tspath.RootedPath) tspath.RootedPath {
				if calls.Add(1) == 1 {
					panic("boom")
				}
				return osvfs.FS().Realpath(p)
			},
		}
		cached := &cachedBOMSourceFS{FS: spy, unifyStat: true, hierarchicalRealpath: true}
		cached.reset(false)

		var recovered any
		func() {
			defer func() { recovered = recover() }()
			_ = cached.Realpath(filePath)
		}()
		if recovered != "boom" {
			t.Fatalf("panic = %v, want boom", recovered)
		}
		want := osvfs.FS().Realpath(filePath)
		if got := cached.Realpath(filePath); got != want {
			t.Fatalf("retry Realpath = %q, want %q", got, want)
		}
	})

	t.Run("does not retain caller backing buffer", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		path := writeTestFile(t, dir, "detach.ts", []byte("export {};\n"))
		fsys := NewCachedDiskFS()
		want := osvfs.FS().Realpath(tspath.RootedPath(path))

		probe := func() weak.Pointer[byte] {
			backing := path + strings.Repeat(" ", (1<<20)-len(path))
			got := fsys.Realpath(tspath.RootedPath(backing[:len(path)]))
			if got != want {
				t.Fatalf("Realpath = %q, want %q", got, want)
			}
			return weak.Make(unsafe.StringData(backing))
		}
		ptr := probe()
		deadline := time.Now().Add(5 * time.Second)
		for ptr.Value() != nil {
			if time.Now().After(deadline) {
				t.Fatal("cachedBOMSourceFS.Realpath retained caller 1 MiB backing buffer")
			}
			runtime.GC()
			runtime.Gosched()
		}
		runtime.KeepAlive(fsys)
	})
}

func TestCachedBOMSourceFSRealpathUnixLiteralBackslashDir(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows treats backslash as a path separator")
	}

	dir := t.TempDir()
	// Literal backslash directory "a\b" alongside nested directory "a/b".
	literalDir := filepath.Join(dir, `a\b`)
	nestedDir := filepath.Join(dir, "a", "b")
	if err := os.MkdirAll(literalDir, 0o755); err != nil {
		t.Fatalf("mkdir literal backslash dir: %v", err)
	}
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatalf("mkdir nested dir: %v", err)
	}
	realTarget := writeTestFile(t, dir, "real.ts", []byte("export const real = 1;\n"))
	writeTestFile(t, nestedDir, "index.ts", []byte("export const decoy = 2;\n"))
	if err := os.Symlink(filepath.FromSlash(realTarget), filepath.Join(literalDir, "index.ts")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	aliasDir := filepath.Join(dir, "alias")
	if err := os.Symlink(literalDir, aliasDir); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}

	// Also ensure a symlink "c/d -> decoy" is not poisoned when "alias2 -> c\d".
	literalDir2 := filepath.Join(dir, `c\d`)
	decoyTarget := filepath.Join(dir, "decoy-target")
	if err := os.MkdirAll(literalDir2, 0o755); err != nil {
		t.Fatalf("mkdir literalDir2: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "c"), 0o755); err != nil {
		t.Fatalf("mkdir c: %v", err)
	}
	if err := os.MkdirAll(decoyTarget, 0o755); err != nil {
		t.Fatalf("mkdir decoyTarget: %v", err)
	}
	writeTestFile(t, literalDir2, "file.ts", []byte("export const ok = 1;\n"))
	cdLink := filepath.Join(dir, "c", "d")
	if err := os.Symlink(decoyTarget, cdLink); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	aliasDir2 := filepath.Join(dir, "alias2")
	if err := os.Symlink(literalDir2, aliasDir2); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	baseline := osvfs.FS()
	aliasIndex := tspath.RootedPath(tspath.NormalizePath(filepath.Join(aliasDir, "index.ts")))
	alias2File := tspath.RootedPath(tspath.NormalizePath(filepath.Join(aliasDir2, "file.ts")))
	cdPath := tspath.RootedPath(tspath.NormalizePath(cdLink))
	wantReal := baseline.Realpath(tspath.RootedPath(realTarget))
	wantAliasIndex := baseline.Realpath(aliasIndex)
	if wantAliasIndex != wantReal {
		t.Fatalf("baseline osvfs.Realpath(%q) = %q, want %q", aliasIndex, wantAliasIndex, wantReal)
	}
	wantCD := baseline.Realpath(cdPath)

	for _, prewarm := range []bool{false, true} {
		label := "cold-entries"
		if prewarm {
			label = "prewarmed-a-b-entries"
		}
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			fsys := NewCachedDiskFS()
			if prewarm {
				// Pre-populate GetAccessibleEntries for unrelated "a/b" to prove
				// cached listings for "a/b" are never used for "alias -> a\b".
				_ = fsys.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(tspath.NormalizePath(nestedDir)))
			}
			for pass := range 2 {
				if got := fsys.Realpath(aliasIndex); got != wantAliasIndex {
					t.Fatalf("pass=%d Realpath(%q) = %q, want %q", pass, aliasIndex, got, wantAliasIndex)
				}
				if got, want := fsys.Realpath(alias2File), baseline.Realpath(alias2File); got != want {
					t.Fatalf("pass=%d Realpath(%q) = %q, want %q", pass, alias2File, got, want)
				}
				if got := fsys.Realpath(cdPath); got != wantCD {
					t.Fatalf("pass=%d Realpath(%q) = %q, want %q (poisoned by alias2 -> c\\d)", pass, cdPath, got, wantCD)
				}
			}
		})
	}
}

func TestCachedBOMSourceFSRealpathUnsearchable0400Dir(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires non-root Unix permission enforcement")
	}

	dir := t.TempDir()
	targetDir := filepath.Join(dir, "target")
	subDir := filepath.Join(targetDir, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir target/sub: %v", err)
	}
	targetIndex := writeTestFile(t, targetDir, "index.ts", []byte("export const disk = 1;\n"))
	writeTestFile(t, subDir, "leaf.ts", []byte("export const leaf = 2;\n"))

	aliasDir := filepath.Join(dir, "alias")
	if err := os.Symlink(targetDir, aliasDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	// Readable (0755) directory containing a 0000 file must still resolve through
	// its symlink because POSIX lstat only requires +x on the directory.
	readableDir := filepath.Join(dir, "readable")
	if err := os.MkdirAll(readableDir, 0o755); err != nil {
		t.Fatalf("mkdir readable: %v", err)
	}
	unreadableFile := writeTestFile(t, readableDir, "secret.ts", []byte("export const secret = 1;\n"))
	if err := os.Chmod(filepath.FromSlash(unreadableFile), 0o000); err != nil {
		t.Fatalf("chmod 0000 file: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.FromSlash(unreadableFile), 0o644) })
	readableAlias := filepath.Join(dir, "readable-alias")
	if err := os.Symlink(readableDir, readableAlias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	// Clear execute/search bit on target while keeping read bit (0400).
	if err := os.Chmod(targetDir, 0o400); err != nil {
		t.Fatalf("chmod 0400 target: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(targetDir, 0o700) })

	aliasIndex := tspath.RootedPath(tspath.NormalizePath(filepath.Join(aliasDir, "index.ts")))
	aliasLeaf := tspath.RootedPath(tspath.NormalizePath(filepath.Join(aliasDir, "sub", "leaf.ts")))
	readableAliasSecret := tspath.RootedPath(tspath.NormalizePath(filepath.Join(readableAlias, "secret.ts")))
	baseline := osvfs.FS()

	// Sanity check: on non-root Unix, osvfs cannot traverse the 0400 directory.
	if got := baseline.Realpath(aliasIndex); got != aliasIndex {
		t.Skipf("host filesystem allowed traversing 0400 dir (%q -> %q)", aliasIndex, got)
	}
	wantReadableSecret := baseline.Realpath(readableAliasSecret)

	for _, preReadDir := range []bool{false, true} {
		label := "direct"
		if preReadDir {
			label = "after-ReadDir"
		}
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			disk := NewCachedDiskFS()
			if preReadDir {
				// ReadDir succeeds on 0400 directories; caching entries must not
				// bypass the missing +x searchability check.
				_ = disk.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(tspath.NormalizePath(targetDir)))
				_ = disk.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(tspath.NormalizePath(aliasDir)))
			}
			for pass := range 2 {
				if got := disk.Realpath(aliasIndex); got != aliasIndex {
					t.Fatalf("pass=%d Realpath(%q) = %q, want unchanged %q", pass, aliasIndex, got, aliasIndex)
				}
				if got := disk.Realpath(aliasLeaf); got != aliasLeaf {
					t.Fatalf("pass=%d Realpath(%q) = %q, want unchanged %q", pass, aliasLeaf, got, aliasLeaf)
				}
				if got := disk.Realpath(readableAliasSecret); got != wantReadableSecret {
					t.Fatalf("pass=%d Realpath(%q) = %q, want %q", pass, readableAliasSecret, got, wantReadableSecret)
				}
			}

			// OverlayVFS buffer at target/index.ts must not be served for the
			// inaccessible alias/index.ts.
			overlay := hostfs.NewOverlayVFS(disk, map[string]string{
				targetIndex: "export const overlay = 99;\n",
			})
			aliasFile := tspath.RootedFilePathFromPath(aliasIndex)
			if text, ok := overlay.ReadFile(aliasFile); ok || text != "" {
				t.Fatalf("OverlayVFS.ReadFile(%q) = (%q, %v), want (\"\", false)", aliasIndex, text, ok)
			}
			if overlay.FileExists(aliasFile) {
				t.Fatalf("OverlayVFS.FileExists(%q) = true, want false", aliasIndex)
			}
		})
	}
}

func testPlatformPathMax() int {
	switch runtime.GOOS {
	case "darwin", "freebsd", "netbsd", "openbsd", "dragonfly":
		return 1024
	case "linux":
		return 4096
	default:
		return 1024
	}
}

func TestCachedBOMSourceFSRealpathLongExpandedPathFallsBack(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX relative directory symlink exceeding PATH_MAX on expansion")
	}

	root := t.TempDir()
	baseline := osvfs.FS()
	realRoot := baseline.Realpath(tspath.RootedPath(tspath.NormalizePath(root))).AsString()
	limit := testPlatformPathMax()

	// Build a deeply nested physical directory close to PATH_MAX so realDeep
	// itself is reachable, while realDeep + "/" + longName exceeds PATH_MAX.
	deepDir := root
	realDeepLen := len(realRoot)
	segment := strings.Repeat("d", 50)
	for i := 0; realDeepLen+1+len(segment) <= limit-30; i++ {
		seg := fmt.Sprintf("d%02d_%s", i, segment[:46])
		deepDir = filepath.Join(deepDir, seg)
		realDeepLen += 1 + len(seg)
	}
	if err := os.MkdirAll(deepDir, 0o755); err != nil {
		t.Fatalf("mkdir deepDir (real len=%d): %v", realDeepLen, err)
	}

	relTarget, err := filepath.Rel(root, deepDir)
	if err != nil {
		t.Fatalf("rel path to deepDir: %v", err)
	}
	aliasDir := filepath.Join(root, "s")
	if err := os.Symlink(relTarget, aliasDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	longName := strings.Repeat("x", 72) + ".ts"
	aliasChildHost := filepath.Join(aliasDir, longName)
	const fileContent = "export const longPathOk = 1;\n"
	if err := os.WriteFile(aliasChildHost, []byte(fileContent), 0o644); err != nil {
		t.Fatalf("write via short symlink alias (%d bytes): %v", len(aliasChildHost), err)
	}
	// Remove the long leaf through the short alias before t.TempDir cleanup
	// walks deepDir, which would otherwise hit ENAMETOOLONG on the expanded path.
	t.Cleanup(func() { _ = os.Remove(aliasChildHost) })

	aliasChild := tspath.RootedPath(tspath.NormalizePath(aliasChildHost))
	aliasChildFile := tspath.RootedFilePathFromPath(aliasChild)
	if !baseline.FileExists(aliasChildFile) {
		t.Fatalf("baseline osvfs.FileExists(%q) = false, want true", aliasChild)
	}
	wantRealpath := baseline.Realpath(aliasChild)
	if wantRealpath != aliasChild {
		t.Skipf("host OS accepted expanded path beyond %d bytes (%q -> %q)", limit, aliasChild, wantRealpath)
	}

	for _, preReadDir := range []bool{false, true} {
		label := "cold"
		if preReadDir {
			label = "prewarmed-entries"
		}
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			disk := NewCachedDiskFS()
			if preReadDir {
				_ = disk.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(tspath.NormalizePath(aliasDir)))
			}
			for pass := range 2 {
				got := disk.Realpath(aliasChild)
				if got != wantRealpath {
					t.Fatalf("pass=%d Realpath(%q) = %q (len=%d), want %q (len=%d)",
						pass, aliasChild, got, len(got), wantRealpath, len(wantRealpath))
				}
				gotFile := tspath.RootedFilePathFromPath(got)
				if !disk.FileExists(gotFile) {
					t.Fatalf("pass=%d FileExists(%q) = false, want true", pass, gotFile)
				}
				if text, ok := disk.ReadFile(gotFile); !ok || text != fileContent {
					t.Fatalf("pass=%d ReadFile(%q) = (%q, %v), want (%q, true)", pass, gotFile, text, ok, fileContent)
				}
			}
		})
	}
}

func TestCachedBOMSourceFSRealpathOverlongInputSymlinkToShortTargetFallsBack(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX symlink exceeding PATH_MAX on input path")
	}

	root := t.TempDir()
	baseline := osvfs.FS()
	limit := testPlatformPathMax()

	// Create a short physical target directory and file.
	shortTargetDir := filepath.Join(root, "t")
	if err := os.MkdirAll(shortTargetDir, 0o755); err != nil {
		t.Fatalf("mkdir short target: %v", err)
	}
	longName := strings.Repeat("y", 72) + ".ts"
	shortTargetFile := writeTestFile(t, shortTargetDir, longName, []byte("export const shortTarget = 1;\n"))

	// Create a deeply nested directory near PATH_MAX with a symlink "l" -> shortTargetDir
	// so deepDir/l stays below PATH_MAX while deepDir/l/<longName> reaches or exceeds PATH_MAX.
	deepDir := root
	segment := strings.Repeat("d", 50)
	for i := 0; len(deepDir)+1+len(segment) <= limit-30; i++ {
		seg := fmt.Sprintf("d%02d_%s", i, segment[:46])
		deepDir = filepath.Join(deepDir, seg)
	}
	if err := os.MkdirAll(deepDir, 0o755); err != nil {
		t.Fatalf("mkdir deepDir (len=%d): %v", len(deepDir), err)
	}
	linkDir := filepath.Join(deepDir, "l")
	if err := os.Symlink(shortTargetDir, linkDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	overlongAliasHost := filepath.Join(linkDir, longName)
	if len(overlongAliasHost) < limit {
		t.Fatalf("test setup error: overlongAlias len = %d, want >= %d", len(overlongAliasHost), limit)
	}
	overlongAlias := tspath.RootedPath(tspath.NormalizePath(overlongAliasHost))
	overlongAliasFile := tspath.RootedFilePathFromPath(overlongAlias)
	wantRealpath := baseline.Realpath(overlongAlias)

	// Verify the hierarchical fast path is bypassed even when parent dir and
	// entries are already cached (including direct joinVerifiedChild symmetry).
	spy := &hierarchicalRealpathSpyFS{FS: baseline}
	cached := &cachedBOMSourceFS{FS: spy, unifyStat: true, hierarchicalRealpath: true}
	cached.reset(false)
	normLinkDir := tspath.NormalizePath(linkDir)
	_ = cached.Realpath(tspath.RootedPath(normLinkDir))
	_ = cached.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(tspath.NormalizePath(shortTargetDir)))
	beforeCalls := spy.realpathCalls.Load()
	if got := cached.Realpath(overlongAlias); got != wantRealpath {
		t.Fatalf("spy Realpath(%q) = %q, want %q", overlongAlias, got, wantRealpath)
	}
	if delta := spy.realpathCalls.Load() - beforeCalls; delta != 1 {
		t.Fatalf("overlong input path underlying Realpath calls = %d, want 1 (must bypass hierarchical shortcut)", delta)
	}

	// Verify NewCachedDiskFS parity on cold & warm lookups and OverlayVFS parity.
	baseOverlay := hostfs.NewOverlayVFS(baseline, map[string]string{
		shortTargetFile: "export const overlaySecret = 99;\n",
	})
	wantOverlayExists := baseOverlay.FileExists(overlongAliasFile)
	wantOverlayText, wantOverlayOK := baseOverlay.ReadFile(overlongAliasFile)

	for _, preReadDir := range []bool{false, true} {
		label := "cold"
		if preReadDir {
			label = "prewarmed-entries"
		}
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			disk := NewCachedDiskFS()
			if preReadDir {
				_ = disk.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(normLinkDir))
				_ = disk.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(tspath.NormalizePath(shortTargetDir)))
			}
			for pass := range 2 {
				if got := disk.Realpath(overlongAlias); got != wantRealpath {
					t.Fatalf("pass=%d Realpath(%q) = %q, want %q", pass, overlongAlias, got, wantRealpath)
				}
			}
			overlay := hostfs.NewOverlayVFS(disk, map[string]string{
				shortTargetFile: "export const overlaySecret = 99;\n",
			})
			if got := overlay.FileExists(overlongAliasFile); got != wantOverlayExists {
				t.Fatalf("OverlayVFS.FileExists(%q) = %v, want %v", overlongAlias, got, wantOverlayExists)
			}
			if gotText, gotOK := overlay.ReadFile(overlongAliasFile); gotOK != wantOverlayOK || gotText != wantOverlayText {
				t.Fatalf("OverlayVFS.ReadFile(%q) = (%q, %v), want (%q, %v)", overlongAlias, gotText, gotOK, wantOverlayText, wantOverlayOK)
			}
			// On OSes where Realpath fails ENAMETOOLONG on overlongAlias (e.g. Linux),
			// confirm OverlayVFS never serves the short target's overlay buffer.
			if wantRealpath == overlongAlias && (wantOverlayExists || wantOverlayOK) {
				t.Fatalf("unexpected overlay hit when Realpath preserved overlong alias")
			}
		})
	}
}

func TestCachedBOMSourceFSRealpathDarwinACLDenyReadAttr(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" || os.Geteuid() == 0 {
		t.Skip("requires non-root macOS ACL support")
	}
	currentUser, err := user.Current()
	if err != nil || currentUser.Username == "" {
		t.Skipf("unable to determine current username: %v", err)
	}

	dir := t.TempDir()
	realDir := filepath.Join(dir, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatalf("mkdir real: %v", err)
	}
	realFile := writeTestFile(t, realDir, "file.ts", []byte("export const disk = 1;\n"))
	realFileHost := filepath.FromSlash(realFile)
	aliasDir := filepath.Join(dir, "alias")
	if err := os.Symlink(realDir, aliasDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	aclRule := currentUser.Username + " deny readattr,read"
	if out, err := exec.Command("chmod", "+a", aclRule, realFileHost).CombinedOutput(); err != nil {
		t.Skipf("chmod +a ACL unsupported on temp volume: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	t.Cleanup(func() { _ = exec.Command("chmod", "-N", realFileHost).Run() })

	baseline := osvfs.FS()
	aliasFile := tspath.RootedPath(tspath.NormalizePath(filepath.Join(aliasDir, "file.ts")))
	aliasFilePath := tspath.RootedFilePathFromPath(aliasFile)
	wantRealpath := baseline.Realpath(aliasFile)
	if wantRealpath != aliasFile {
		t.Skipf("host filesystem allowed readattr despite ACL (%q -> %q)", aliasFile, wantRealpath)
	}

	for _, preReadDir := range []bool{false, true} {
		label := "cold"
		if preReadDir {
			label = "prewarmed-entries"
		}
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			disk := NewCachedDiskFS()
			if preReadDir {
				_ = disk.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(tspath.NormalizePath(realDir)))
				_ = disk.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(tspath.NormalizePath(aliasDir)))
			}
			for pass := range 2 {
				if got := disk.Realpath(aliasFile); got != aliasFile {
					t.Fatalf("pass=%d Realpath(%q) = %q, want unchanged %q", pass, aliasFile, got, aliasFile)
				}
			}
			overlay := hostfs.NewOverlayVFS(disk, map[string]string{
				realFile: "export const overlay = 99;\n",
			})
			if overlay.FileExists(aliasFilePath) {
				t.Fatalf("OverlayVFS.FileExists(%q) = true, want false", aliasFile)
			}
			if text, ok := overlay.ReadFile(aliasFilePath); ok || text != "" {
				t.Fatalf("OverlayVFS.ReadFile(%q) = (%q, %v), want (\"\", false)", aliasFile, text, ok)
			}
		})
	}
}

func TestCachedBOMSourceFSRealpathUncleanedSymlinkIntermediateENAMETOOLONG(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX uncleaned symlink target intermediate PATH_MAX")
	}

	root := t.TempDir()
	baseline := osvfs.FS()
	realRoot := baseline.Realpath(tspath.RootedPath(tspath.NormalizePath(root))).AsString()
	limit := testPlatformPathMax()

	// Build a canonical physical directory D whose final file path D/<longName>
	// stays strictly below PATH_MAX, while an uncleaned symlink target prefix
	// ("/private/.." on darwin or "/tmp/.." on linux) pushes the intermediate
	// symlink expansion past PATH_MAX.
	prefix := "/tmp/.."
	if runtime.GOOS == "darwin" {
		prefix = "/private/.."
	}
	const longNameLen = 67
	deepDir := filepath.FromSlash(realRoot)
	for i := 0; len(deepDir)+1+50+1+longNameLen < limit; i++ {
		seg := fmt.Sprintf("d%02d_%s", i, strings.Repeat("p", 46))
		deepDir = filepath.Join(deepDir, seg)
	}
	if err := os.MkdirAll(deepDir, 0o755); err != nil {
		t.Fatalf("mkdir deepDir (len=%d): %v", len(deepDir), err)
	}
	longName := strings.Repeat("z", longNameLen-3) + ".ts"
	physFile := writeTestFile(t, deepDir, longName, []byte("export const phys = 1;\n"))
	if len(physFile) >= limit {
		t.Fatalf("test setup error: physical file len = %d, want < %d", len(physFile), limit)
	}

	uncleanedTarget := prefix + filepath.ToSlash(deepDir)
	if len(uncleanedTarget)+1+len(longName) < limit {
		// Pad one final short subdir so uncleaned intermediate reaches >= limit
		// while final physFile stays < limit.
		padLen := limit - (len(uncleanedTarget) + 1 + len(longName))
		if padLen >= 1 && len(physFile)+1+padLen < limit {
			deepDir = filepath.Join(deepDir, strings.Repeat("q", padLen))
			if err := os.MkdirAll(deepDir, 0o755); err != nil {
				t.Fatalf("mkdir padded deepDir: %v", err)
			}
			physFile = writeTestFile(t, deepDir, longName, []byte("export const phys = 1;\n"))
			uncleanedTarget = prefix + filepath.ToSlash(deepDir)
		}
	}
	aliasDir := filepath.Join(root, "u")
	if err := os.Symlink(uncleanedTarget, aliasDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	aliasChild := tspath.RootedPath(tspath.NormalizePath(filepath.Join(aliasDir, longName)))
	aliasChildFile := tspath.RootedFilePathFromPath(aliasChild)
	wantRealpath := baseline.Realpath(aliasChild)
	baseOverlay := hostfs.NewOverlayVFS(baseline, map[string]string{
		physFile: "export const overlay = 99;\n",
	})
	wantOverlayExists := baseOverlay.FileExists(aliasChildFile)
	wantOverlayText, wantOverlayOK := baseOverlay.ReadFile(aliasChildFile)

	for _, preReadDir := range []bool{false, true} {
		label := "cold"
		if preReadDir {
			label = "prewarmed-entries"
		}
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			disk := NewCachedDiskFS()
			if preReadDir {
				_ = disk.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(tspath.NormalizePath(deepDir)))
				_ = disk.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(tspath.NormalizePath(aliasDir)))
			}
			for pass := range 2 {
				if got := disk.Realpath(aliasChild); got != wantRealpath {
					t.Fatalf("pass=%d Realpath(%q) = %q, want %q", pass, aliasChild, got, wantRealpath)
				}
			}
			overlay := hostfs.NewOverlayVFS(disk, map[string]string{
				physFile: "export const overlay = 99;\n",
			})
			if got := overlay.FileExists(aliasChildFile); got != wantOverlayExists {
				t.Fatalf("OverlayVFS.FileExists(%q) = %v, want %v", aliasChild, got, wantOverlayExists)
			}
			if gotText, gotOK := overlay.ReadFile(aliasChildFile); gotOK != wantOverlayOK || gotText != wantOverlayText {
				t.Fatalf("OverlayVFS.ReadFile(%q) = (%q, %v), want (%q, %v)", aliasChild, gotText, gotOK, wantOverlayText, wantOverlayOK)
			}
		})
	}
}

func TestCachedBOMSourceFSRealpathNeverEnumeratesColdDirectories(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	baseline := osvfs.FS()
	canonDir := baseline.Realpath(tspath.RootedPath(tspath.NormalizePath(dir))).AsString()

	// Populate a node_modules-like directory with 100 directory symlinks (pkg-0000..pkg-0099)
	// plus regular files.
	pkgTarget := filepath.Join(dir, "pkg-target")
	modDir := filepath.Join(dir, "node_modules")
	if err := os.MkdirAll(pkgTarget, 0o755); err != nil {
		t.Fatalf("mkdir pkgTarget: %v", err)
	}
	writeTestFile(t, pkgTarget, "package.json", []byte(`{"name":"pkg-0000","types":"index.d.ts"}`))
	writeTestFile(t, pkgTarget, "index.d.ts", []byte("export declare const x: number;\n"))
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatalf("mkdir node_modules: %v", err)
	}
	for i := range 100 {
		link := filepath.Join(modDir, fmt.Sprintf("pkg-%04d", i))
		if err := os.Symlink(pkgTarget, link); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
	}
	const siblingCount = 10
	siblings := make([]tspath.RootedPath, siblingCount)
	canonModDir := canonDir + "/node_modules"
	for i := range siblingCount {
		writeTestFile(t, modDir, fmt.Sprintf("file-%02d.ts", i), []byte("export {};\n"))
		siblings[i] = tspath.RootedPath(fmt.Sprintf("%s/file-%02d.ts", canonModDir, i))
	}
	appFile := canonDir + "/app.ts"

	// 1. Single-import speculative extension probes (.ts, .tsx, .d.ts) and missing
	// package probes through OverlayVFS must NEVER trigger GetAccessibleEntries
	// on an unlisted node_modules directory.
	disk := NewCachedDiskFS()
	overlay := hostfs.NewOverlayVFS(disk, map[string]string{
		appFile: "import { x } from 'pkg-0000';\n",
	})
	speculativeCandidates := []string{
		canonModDir + "/pkg-0000.ts",
		canonModDir + "/pkg-0000.tsx",
		canonModDir + "/pkg-0000.d.ts",
		canonModDir + "/missing.ts",
		canonModDir + "/missing.tsx",
		canonModDir + "/missing.d.ts",
	}
	for _, candidate := range speculativeCandidates {
		if overlay.FileExists(tspath.RootedFilePathFromAbsolute(candidate)) {
			t.Fatalf("OverlayVFS.FileExists(%q) = true, want false", candidate)
		}
	}
	if _, ok := hostfs.CachedAccessibleEntriesWithCompleteness(disk, tspath.RootedDirectoryPathFromAbsolute(canonModDir)); ok {
		t.Fatal("speculative extension probes through OverlayVFS unexpectedly enumerated cold node_modules")
	}

	// 2. Cold Realpath queries never call GetAccessibleEntries even across 10 siblings;
	// once a caller explicitly enumerates the directory, subsequent canonical siblings
	// reuse the cached listing with 0 leaf Realpath calls.
	spy := &hierarchicalRealpathSpyFS{FS: baseline}
	cached := &cachedBOMSourceFS{FS: spy, unifyStat: true, hierarchicalRealpath: true}
	cached.reset(false)

	for i := range 5 {
		if got, want := cached.Realpath(siblings[i]), baseline.Realpath(siblings[i]); got != want {
			t.Fatalf("cold Realpath(%q) = %q, want %q", siblings[i], got, want)
		}
	}
	if got := spy.entriesCalls.Load(); got != 0 {
		t.Fatalf("cold Realpath triggered %d GetAccessibleEntries calls, want 0", got)
	}

	// Populate the directory listing explicitly, then resolve remaining siblings.
	_ = cached.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(canonModDir))
	callsBeforePrewarmed := spy.realpathCalls.Load()
	for i := 5; i < siblingCount; i++ {
		if got, want := cached.Realpath(siblings[i]), baseline.Realpath(siblings[i]); got != want {
			t.Fatalf("post-listing Realpath(%q) = %q, want %q", siblings[i], got, want)
		}
	}
	// Only 1 underlying Realpath call for canonModDir itself; 0 for siblings[5..9].
	if delta := spy.realpathCalls.Load() - callsBeforePrewarmed; delta != 1 {
		t.Fatalf("post-listing underlying Realpath calls across 5 siblings = %d, want 1 (parent dir only)", delta)
	}
	if got := spy.entriesCalls.Load(); got != 1 {
		t.Fatalf("total GetAccessibleEntries calls = %d, want 1", got)
	}
}

func TestBundledFSShortCircuitsDoubleWrap(t *testing.T) {
	t.Parallel()

	first := BundledFS(CachedFS(NewDiskFSWithBOM()))
	second := BundledFS(first)
	if second != first {
		t.Fatalf("BundledFS double-wrapped an existing *bundledBOMSourceFS: %p != %p", second, first)
	}
}

func TestSingleFlightQueryNilInterfaceAndWaitGroupResult(t *testing.T) {
	t.Parallel()

	t.Run("nil error interface first cached and concurrent", func(t *testing.T) {
		t.Parallel()

		var cache sync.Map
		var calls atomic.Int32
		entered := make(chan struct{})
		release := make(chan struct{})

		query := func(k string) error {
			if calls.Add(1) == 1 {
				close(entered)
				<-release
			}
			return nil
		}

		const workers = 8
		errs := make([]error, workers)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[0] = hostfs.SingleFlightQuery(&cache, "nil-err", strings.Clone, query)
		}()
		<-entered

		for i := 1; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				errs[idx] = hostfs.SingleFlightQuery(&cache, "nil-err", strings.Clone, query)
			}(i)
		}
		close(release)
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				t.Fatalf("concurrent worker %d got %v, want nil", i, err)
			}
		}
		// Cached fast-path hit returning nil interface must not panic.
		if err := hostfs.SingleFlightQuery(&cache, "nil-err", strings.Clone, query); err != nil {
			t.Fatalf("cached nil error lookup got %v, want nil", err)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("nil error query calls = %d, want 1", got)
		}

		// Non-nil interface value also round-trips cleanly.
		sentinel := errors.New("sentinel")
		var errCalls atomic.Int32
		for range 2 {
			got := hostfs.SingleFlightQuery(&cache, "non-nil-err", strings.Clone, func(string) error {
				errCalls.Add(1)
				return sentinel
			})
			if !errors.Is(got, sentinel) {
				t.Fatalf("non-nil error lookup = %v, want %v", got, sentinel)
			}
		}
		if got := errCalls.Load(); got != 1 {
			t.Fatalf("non-nil error query calls = %d, want 1", got)
		}
	})

	t.Run("*sync.WaitGroup result does not collide with pending flight", func(t *testing.T) {
		t.Parallel()

		var cache sync.Map
		var calls atomic.Int32
		// Keep count > 0 on the returned WaitGroup so mistaking it for an
		// in-flight marker and calling Wait() would deadlock immediately.
		returnedWG := new(sync.WaitGroup)
		returnedWG.Add(1)
		defer returnedWG.Done()

		first := hostfs.SingleFlightQuery(&cache, "wg-key", strings.Clone, func(string) *sync.WaitGroup {
			calls.Add(1)
			return returnedWG
		})
		if first != returnedWG {
			t.Fatalf("first *sync.WaitGroup lookup = %p, want %p", first, returnedWG)
		}
		second := hostfs.SingleFlightQuery(&cache, "wg-key", strings.Clone, func(string) *sync.WaitGroup {
			calls.Add(1)
			return new(sync.WaitGroup)
		})
		if second != returnedWG {
			t.Fatalf("cached *sync.WaitGroup lookup = %p, want %p", second, returnedWG)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("*sync.WaitGroup query calls = %d, want 1", got)
		}

		// Typed-nil *sync.WaitGroup also caches without panicking or colliding.
		var nilWGCalls atomic.Int32
		for range 2 {
			got := hostfs.SingleFlightQuery(&cache, "nil-wg-key", strings.Clone, func(string) *sync.WaitGroup {
				nilWGCalls.Add(1)
				return nil
			})
			if got != nil {
				t.Fatalf("nil *sync.WaitGroup lookup = %p, want nil", got)
			}
		}
		if got := nilWGCalls.Load(); got != 1 {
			t.Fatalf("nil *sync.WaitGroup query calls = %d, want 1", got)
		}
	})
}
