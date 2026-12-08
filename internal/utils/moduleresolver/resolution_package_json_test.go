package moduleresolver

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils"
)

type emptyResolutionBase struct{ vfs.FS }

func (emptyResolutionBase) FileExists(tspath.RootedFilePath) bool           { return false }
func (emptyResolutionBase) ReadFile(tspath.RootedFilePath) (string, bool)   { return "", false }
func (emptyResolutionBase) DirectoryExists(tspath.RootedDirectoryPath) bool { return false }
func (emptyResolutionBase) GetAccessibleEntries(tspath.RootedDirectoryPath) vfs.Entries {
	return vfs.Entries{}
}

type countingOverlayFS struct {
	vfs.FS
	base     vfs.FS
	mu       sync.Mutex
	files    map[string]string
	overlay  vfs.FS
	failRead map[string]bool
	reads    map[string]int
}

func newCountingOverlayFS(initial map[string]string) *countingOverlayFS {
	base := emptyResolutionBase{iovfs.From(fstest.MapFS{}, tspath.CaseSensitive)}
	cloned := make(map[string]string, len(initial))
	for k, v := range initial {
		cloned[tspath.NormalizePath(k)] = v
	}
	return &countingOverlayFS{
		FS:      base,
		base:    base,
		files:   cloned,
		overlay: utils.NewOverlayVFS(base, cloned),
		reads:   make(map[string]int),
	}
}

func (f *countingOverlayFS) setFile(path, content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[tspath.NormalizePath(path)] = content
	f.overlay = utils.NewOverlayVFS(f.base, f.files)
}

func (f *countingOverlayFS) deleteFiles(paths ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range paths {
		delete(f.files, tspath.NormalizePath(p))
	}
	f.overlay = utils.NewOverlayVFS(f.base, f.files)
}

func (f *countingOverlayFS) setFailRead(path string, fail bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failRead == nil {
		f.failRead = make(map[string]bool)
	}
	f.failRead[tspath.NormalizePath(path)] = fail
}

func (f *countingOverlayFS) readCount(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[tspath.NormalizePath(path)]
}

func (f *countingOverlayFS) currentOverlay() vfs.FS {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.overlay
}

func (f *countingOverlayFS) FileExists(path tspath.RootedFilePath) bool {
	return f.currentOverlay().FileExists(path)
}

func (f *countingOverlayFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	return f.currentOverlay().DirectoryExists(path)
}

func (f *countingOverlayFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	return f.currentOverlay().GetAccessibleEntries(path)
}

func (f *countingOverlayFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	return f.currentOverlay().Stat(path)
}

func (f *countingOverlayFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	return f.currentOverlay().Realpath(path)
}

func (f *countingOverlayFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	norm := tspath.NormalizePath(path.AsString())
	f.mu.Lock()
	f.reads[norm]++
	fail := f.failRead[norm]
	overlay := f.overlay
	f.mu.Unlock()
	if fail {
		return "", false
	}
	return overlay.ReadFile(path)
}

func programForCountingFS(tb testing.TB, fsys vfs.FS, root, entry string) *program.Program {
	tb.Helper()
	host := utils.CreateCompilerHost(root, fsys)
	raw, err := utils.CreateProgramFromOptions(true, &core.CompilerOptions{NoLib: core.TSTrue}, []string{entry}, host)
	if err != nil {
		tb.Fatalf("CreateProgramFromOptions: %v", err)
	}
	return program.NewFromCompiler(raw)
}

func TestEncodeConditionsKeyMatchesJSONMarshal(t *testing.T) {
	t.Parallel()

	cases := [][]string{
		nil,
		{},
		{"node", "require", "import"},
		{"types", "import", "esm2020", "default"},
		{`quote"cond`, `slash\cond`, "html<>&", "line\nbreak", "unicode-条件"},
	}
	for _, tc := range cases {
		want, err := json.Marshal(tc)
		if err != nil {
			t.Fatalf("json.Marshal(%v): %v", tc, err)
		}
		if got := encodeConditionsKey(tc); got != string(want) {
			t.Fatalf("encodeConditionsKey(%#v) = %q, want %q", tc, got, string(want))
		}
	}
}

func TestPackageJSONPositiveCacheSkipsRepeatedReadFileAndPreservesOverlaySafety(t *testing.T) {
	t.Parallel()

	const root = "/pkg-positive-cache"
	appPkg := root + "/package.json"
	depPkg := root + "/node_modules/dep/package.json"
	laterPkg := root + "/node_modules/later/package.json"

	initial := map[string]string{
		root + "/entry.js":                    "export {};",
		appPkg:                                `{"name":"app","imports":{"#dep":"dep"}}`,
		depPkg:                                `{"name":"dep","exports":{".":{"import":"./esm.js","require":"./cjs.js"}}}`,
		root + "/node_modules/dep/esm.js":     "export {};",
		root + "/node_modules/dep/cjs.js":     "module.exports = {};",
		laterPkg:                              `{"name":"later","main":"./main.js"}`,
		root + "/node_modules/later/index.js": "export {};",
		root + "/node_modules/later/main.js":  "export {};",
	}
	const importersCount = 16
	importers := make([]string, importersCount)
	for i := range importers {
		importers[i] = fmt.Sprintf("%s/src/dir%d/index.js", root, i)
		initial[importers[i]] = "export {};"
	}

	fsys := newCountingOverlayFS(initial)
	fsys.setFailRead(laterPkg, true)
	p := programForCountingFS(t, fsys, root, root+"/entry.js")
	// Reset any reads performed by CreateProgramFromOptions before moduleresolver runs.
	fsys.mu.Lock()
	clear(fsys.reads)
	fsys.mu.Unlock()

	opts := Options{Conditions: []string{"node", "import"}, NodeExports: true}
	for _, importer := range importers {
		got := Resolve(p, "#dep", importer, opts)
		if got.Error != "" || got.Path != root+"/node_modules/dep/esm.js" {
			t.Fatalf("Resolve(#dep from %s) = %+v, want %s/node_modules/dep/esm.js", importer, got, root)
		}
	}
	if reads := fsys.readCount(appPkg); reads != 1 {
		t.Fatalf("app package.json ReadFile count = %d, want 1", reads)
	}
	if reads := fsys.readCount(depPkg); reads != 1 {
		t.Fatalf("dep package.json ReadFile count = %d, want 1", reads)
	}

	// Failed package.json reads (!ok) must remain uncached so a later overlay read succeeds.
	fallbackBefore := Resolve(p, "later", root+"/src/dir0/index.js", Options{})
	if fallbackBefore.Error != "" || fallbackBefore.Path != root+"/node_modules/later/index.js" {
		t.Fatalf("expected index.js fallback when later/package.json ReadFile fails, got %+v", fallbackBefore)
	}
	if reads := fsys.readCount(laterPkg); reads != 1 {
		t.Fatalf("later/package.json ReadFile count after failed read = %d, want 1", reads)
	}

	fsys.setFailRead(laterPkg, false)
	resolvedAfter := Resolve(p, "later", root+"/src/dir1/index.js", Options{})
	if resolvedAfter.Error != "" || resolvedAfter.Path != root+"/node_modules/later/main.js" {
		t.Fatalf("expected 'later' to resolve main.js once ReadFile succeeds, got %+v", resolvedAfter)
	}
	// Subsequent distinct-directory resolution now hits the positive cache without re-reading.
	resolvedCached := Resolve(p, "later", root+"/src/dir2/index.js", Options{})
	if resolvedCached.Error != "" || resolvedCached.Path != root+"/node_modules/later/main.js" {
		t.Fatalf("expected cached 'later' resolution to succeed, got %+v", resolvedCached)
	}
	if reads := fsys.readCount(laterPkg); reads != 2 {
		t.Fatalf("later/package.json ReadFile count after positive cache hit = %d, want 2", reads)
	}

	// Missing package.json files added later to an overlay also resolve cleanly.
	addedPkg := root + "/node_modules/added/package.json"
	if before := Resolve(p, "added", root+"/src/dir0/index.js", Options{}); before.Error == "" || before.Path != "" {
		t.Fatalf("expected unresolved 'added' before overlay file creation, got %+v", before)
	}
	fsys.setFile(addedPkg, `{"name":"added","main":"./entry.js"}`)
	fsys.setFile(root+"/node_modules/added/entry.js", "export {};")
	if after := Resolve(p, "added", root+"/src/dir1/index.js", Options{}); after.Error != "" || after.Path != root+"/node_modules/added/entry.js" {
		t.Fatalf("expected 'added' to resolve after overlay file creation, got %+v", after)
	}

	// ResolveWithFS against a custom masked FS must not bypass custom FS via Program's positive cache.
	maskedFS := newCountingOverlayFS(initial)
	maskedFS.deleteFiles(depPkg, root+"/node_modules/dep/esm.js", root+"/node_modules/dep/cjs.js")
	prepared := PrepareOptions(opts)
	maskedResult := prepared.ResolveWithFS(p, maskedFS, "dep", root+"/src/dir2/index.js")
	if maskedResult.Path != "" || maskedResult.Error == "" {
		t.Fatalf("ResolveWithFS leaked positive Program cache across masked FS: %+v", maskedResult)
	}
}

func BenchmarkPackageJSONPositiveCacheCrossDirectory(b *testing.B) {
	const root = "/pkg-cache-bench"
	const dirs = 32
	initial := map[string]string{
		root + "/entry.js":                      "export {};",
		root + "/package.json":                  `{"name":"app","imports":{"#dep":"dep"}}`,
		root + "/node_modules/dep/package.json": `{"name":"dep","exports":{".":{"import":"./esm.js"}}}`,
		root + "/node_modules/dep/esm.js":       "export {};",
	}
	importers := make([]string, dirs)
	for i := range importers {
		importers[i] = fmt.Sprintf("%s/src/dir%d/index.js", root, i)
		initial[importers[i]] = "export {};"
	}
	fsys := newCountingOverlayFS(initial)
	opts := PrepareOptions(Options{Conditions: []string{"node", "import"}, NodeExports: true})

	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		p := programForCountingFS(b, fsys, root, root+"/entry.js")
		// Warm the package.json cache once, then measure 32 distinct-directory misses.
		if got := opts.Resolve(p, "#dep", root+"/entry.js"); got.Error != "" {
			b.Fatal(got.Error)
		}
		b.StartTimer()
		for _, importer := range importers {
			if got := opts.Resolve(p, "#dep", importer); got.Error != "" {
				b.Fatal(got.Error)
			}
		}
	}
}
