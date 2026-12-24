package ruleruntime

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/utils"
)

type countingBOMSourceFS struct {
	vfs.FS
	readBOMCalls atomic.Int64
	statCalls    atomic.Int64
	hasBOM       bool
}

var _ utils.BOMSource = (*countingBOMSourceFS)(nil)

func (f *countingBOMSourceFS) ReadSourceBOM(string) (bool, error) {
	f.readBOMCalls.Add(1)
	return f.hasBOM, nil
}

func (f *countingBOMSourceFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	f.statCalls.Add(1)
	return f.FS.Stat(path)
}

type legacySourceHasBOMFileSystem struct {
	vfs.FS
	hasBOM    bool
	calls     atomic.Int64
	statCalls atomic.Int64
}

func (f *legacySourceHasBOMFileSystem) SourceHasBOM(string) bool {
	f.calls.Add(1)
	return f.hasBOM
}

func (f *legacySourceHasBOMFileSystem) Stat(path tspath.RootedPath) vfs.FileInfo {
	f.statCalls.Add(1)
	return f.FS.Stat(path)
}

type statCountingPlainFS struct {
	vfs.FS
	statCalls atomic.Int64
}

func (f *statCountingPlainFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	f.statCalls.Add(1)
	return f.FS.Stat(path)
}

func parseDiskSourceFile(t *testing.T, path string, decodedText string) *ast.SourceFile {
	t.Helper()
	return parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePathFromAbsolute(path),
		PathKey:  tspath.PathKey(path),
	}, decodedText, core.ScriptKindTS)
}

func TestSourceBOMPrefersBOMSourceWithoutStat(t *testing.T) {
	t.Parallel()

	filePath := tspath.NormalizePath(filepath.Join(t.TempDir(), "clean.ts"))
	const text = "export const a = 1;\n"
	if err := os.WriteFile(filePath, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	sf := parseDiskSourceFile(t, filePath, text)

	for _, want := range []bool{false, true} {
		fs := &countingBOMSourceFS{FS: osvfs.FS(), hasBOM: want}
		bom := NewSourceBOMForFile(fs, sf)
		if bom.Observed() {
			t.Fatal("Observed() = true before Value()")
		}
		if got := bom.Value(); got != want {
			t.Fatalf("Value() = %v, want %v", got, want)
		}
		if !bom.Observed() {
			t.Fatal("Observed() = false after Value()")
		}
		if fs.readBOMCalls.Load() != 1 {
			t.Fatalf("ReadSourceBOM calls = %d, want 1", fs.readBOMCalls.Load())
		}
		if fs.statCalls.Load() != 0 {
			t.Fatalf("Stat calls = %d, want 0 when fs implements BOMSource", fs.statCalls.Load())
		}
		// Repeated calls reuse the cached sync.Once result.
		if got := bom.Value(); got != want || fs.readBOMCalls.Load() != 1 {
			t.Fatalf("second Value() = %v (calls=%d), want %v (calls=1)", got, fs.readBOMCalls.Load(), want)
		}
	}
}

func TestSourceBOMPrefersLegacySourceHasBOMWithoutStat(t *testing.T) {
	t.Parallel()

	filePath := tspath.NormalizePath(filepath.Join(t.TempDir(), "clean.ts"))
	const text = "export const a = 1;\n"
	if err := os.WriteFile(filePath, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	sf := parseDiskSourceFile(t, filePath, text)

	for _, want := range []bool{false, true} {
		fs := &legacySourceHasBOMFileSystem{FS: osvfs.FS(), hasBOM: want}
		bom := NewSourceBOMForFile(fs, sf)
		if got := bom.Value(); got != want {
			t.Fatalf("Value() = %v, want %v", got, want)
		}
		if !bom.Observed() {
			t.Fatal("Observed() = false after Value()")
		}
		if fs.calls.Load() != 1 {
			t.Fatalf("SourceHasBOM calls = %d, want 1", fs.calls.Load())
		}
		if fs.statCalls.Load() != 0 {
			t.Fatalf("Stat calls = %d, want 0 when fs implements legacy SourceHasBOM", fs.statCalls.Load())
		}
	}
}

func TestSourceBOMDiskASCIIFastPathRecordsObserved(t *testing.T) {
	t.Parallel()

	filePath := tspath.NormalizePath(filepath.Join(t.TempDir(), "ascii.ts"))
	const text = "export const ascii = 1;\n"
	if err := os.WriteFile(filePath, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	sf := parseDiskSourceFile(t, filePath, text)
	fs := &statCountingPlainFS{FS: cachedvfs.From(osvfs.FS())}

	bom := NewSourceBOMForFile(fs, sf)
	if bom.Observed() {
		t.Fatal("Observed() = true before Value()")
	}
	if bom.Value() {
		t.Fatal("Value() = true for unmarked ASCII file, want false")
	}
	if !bom.Observed() {
		t.Fatal("Observed() = false after ASCII fast path")
	}
	if fs.statCalls.Load() == 0 {
		t.Fatal("expected plain non-BOM-provider FS to consult Stat on ASCII fast path")
	}
}

func TestSourceBOMDiskFastPathFallbacks(t *testing.T) {
	t.Parallel()

	t.Run("marked utf-8", func(t *testing.T) {
		t.Parallel()
		filePath := tspath.NormalizePath(filepath.Join(t.TempDir(), "marked.ts"))
		const text = "const x = 1;\n"
		if err := os.WriteFile(filePath, []byte(utils.BOM+text), 0o644); err != nil {
			t.Fatal(err)
		}
		sf := parseDiskSourceFile(t, filePath, text)
		bom := NewSourceBOMForFile(cachedvfs.From(osvfs.FS()), sf)
		if !bom.Value() || !bom.Observed() {
			t.Fatalf("Value/Observed = %v/%v, want true/true", bom.Value(), bom.Observed())
		}
	})

	t.Run("stale cached stat after BOM removal", func(t *testing.T) {
		t.Parallel()
		filePath := tspath.NormalizePath(filepath.Join(t.TempDir(), "stale.ts"))
		const text = "const x = 1;\n"
		if err := os.WriteFile(filePath, []byte(utils.BOM+text), 0o644); err != nil {
			t.Fatal(err)
		}
		fs := cachedvfs.From(osvfs.FS())
		if fs.Stat(tspath.RootedPathFromAbsolute(filePath)) == nil {
			t.Fatal("failed to prime cachedvfs stat")
		}
		if err := os.WriteFile(filePath, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		sf := parseDiskSourceFile(t, filePath, text)
		bom := NewSourceBOMForFile(fs, sf)
		if bom.Value() || !bom.Observed() {
			t.Fatalf("Value/Observed = %v/%v, want false/true", bom.Value(), bom.Observed())
		}
	})

	t.Run("nil fs or nil file", func(t *testing.T) {
		t.Parallel()
		bomNilFS := NewSourceBOMForFile(nil, nil)
		if bomNilFS.Value() || bomNilFS.Observed() {
			t.Fatalf("nil fs Value/Observed = %v/%v, want false/false", bomNilFS.Value(), bomNilFS.Observed())
		}
		bomNilFile := NewSourceBOMForFile(osvfs.FS(), nil)
		if bomNilFile.Value() || !bomNilFile.Observed() {
			t.Fatalf("nil file Value/Observed = %v/%v, want false/true", bomNilFile.Value(), bomNilFile.Observed())
		}
	})
}
