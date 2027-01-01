package moduleresolver

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
	"unsafe"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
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
	base         vfs.FS
	mu           sync.Mutex
	files        map[string]string
	overlay      vfs.FS
	failRead     map[string]bool
	reads        map[string]int
	onFileExists func(path string)
	onReadFile   func(path string)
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
		overlay: hostfs.NewOverlayVFS(base, cloned),
		reads:   make(map[string]int),
	}
}

func (f *countingOverlayFS) setFile(path, content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[tspath.NormalizePath(path)] = content
	f.overlay = hostfs.NewOverlayVFS(f.base, f.files)
}

func (f *countingOverlayFS) deleteFiles(paths ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range paths {
		delete(f.files, tspath.NormalizePath(p))
	}
	f.overlay = hostfs.NewOverlayVFS(f.base, f.files)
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
	f.mu.Lock()
	hook := f.onFileExists
	overlay := f.overlay
	f.mu.Unlock()
	exists := overlay.FileExists(path)
	if hook != nil {
		hook(tspath.NormalizePath(path.AsString()))
	}
	return exists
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
	hook := f.onReadFile
	f.mu.Unlock()
	if hook != nil {
		hook(norm)
	}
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
	host := hostfs.CreateCompilerHost(root, fsys)
	raw, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{NoLib: core.TSTrue}, []string{entry}, host)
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
	// Separate subpackage boundaries for testing packageJSONCache failed-read
	// and overlay-creation retries without hitting the bare-specifier ancestor
	// boundary cache across sibling subdirectories.
	for i := range 3 {
		initial[fmt.Sprintf("%s/pkg%d/package.json", root, i)] = "{}"
		initial[fmt.Sprintf("%s/pkg%d/index.js", root, i)] = "export {};"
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
	fallbackBefore := Resolve(p, "later", root+"/pkg0/index.js", Options{})
	if fallbackBefore.Error != "" || fallbackBefore.Path != root+"/node_modules/later/index.js" {
		t.Fatalf("expected index.js fallback when later/package.json ReadFile fails, got %+v", fallbackBefore)
	}
	if reads := fsys.readCount(laterPkg); reads != 1 {
		t.Fatalf("later/package.json ReadFile count after failed read = %d, want 1", reads)
	}
	defaultOpts := defaultOptions(Options{})
	probeFS := &nodeResolutionFS{
		packageCache:  packageJSONCacheFor(p),
		options:       defaultOpts,
		conditionsKey: encodeConditionsKey(defaultOpts.Conditions),
	}
	if probeFS.hasCachedPackageJSON(laterPkg) {
		t.Fatal("hasCachedPackageJSON unexpectedly reported true after failed ReadFile")
	}

	fsys.setFailRead(laterPkg, false)
	resolvedAfter := Resolve(p, "later", root+"/pkg1/index.js", Options{})
	if resolvedAfter.Error != "" || resolvedAfter.Path != root+"/node_modules/later/main.js" {
		t.Fatalf("expected 'later' to resolve main.js once ReadFile succeeds, got %+v", resolvedAfter)
	}
	if !probeFS.hasCachedPackageJSON(laterPkg) {
		t.Fatal("hasCachedPackageJSON reported false after successful cached ReadFile")
	}
	// Subsequent distinct-package resolution now hits the positive cache without re-reading.
	resolvedCached := Resolve(p, "later", root+"/pkg2/index.js", Options{})
	if resolvedCached.Error != "" || resolvedCached.Path != root+"/node_modules/later/main.js" {
		t.Fatalf("expected cached 'later' resolution to succeed, got %+v", resolvedCached)
	}
	if reads := fsys.readCount(laterPkg); reads != 2 {
		t.Fatalf("later/package.json ReadFile count after positive cache hit = %d, want 2", reads)
	}

	// Missing package.json files added later to an overlay also resolve cleanly.
	addedPkg := root + "/node_modules/added/package.json"
	if before := Resolve(p, "added", root+"/pkg0/index.js", Options{}); before.Error == "" || before.Path != "" {
		t.Fatalf("expected unresolved 'added' before overlay file creation, got %+v", before)
	}
	fsys.setFile(addedPkg, `{"name":"added","main":"./entry.js"}`)
	fsys.setFile(root+"/node_modules/added/entry.js", "export {};")
	if after := Resolve(p, "added", root+"/pkg1/index.js", Options{}); after.Error != "" || after.Path != root+"/node_modules/added/entry.js" {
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

func TestPackageJSONConcurrentColdMissDeduplicationAndFailedRetry(t *testing.T) {
	t.Parallel()

	const root = "/pkg-concurrent-cold"
	const workers = 8
	depPkg := root + "/node_modules/dep/package.json"
	retryPkg := root + "/node_modules/retry/package.json"

	initial := map[string]string{
		root + "/entry.js":                    "export {};",
		depPkg:                                `{"name":"dep","exports":{".":{"import":"./esm.js"}}}`,
		root + "/node_modules/dep/esm.js":     "export {};",
		retryPkg:                              `{"name":"retry","main":"./main.js"}`,
		root + "/node_modules/retry/index.js": "export {};",
		root + "/node_modules/retry/main.js":  "export {};",
	}
	importers := make([]string, workers)
	for i := range importers {
		dir := fmt.Sprintf("%s/src/worker%d", root, i)
		importers[i] = dir + "/index.js"
		// Give each worker its own package.json boundary so all 8 workers miss
		// the bare-specifier boundary cache and hit loadCachedPackageJSON together.
		initial[dir+"/package.json"] = "{}"
		initial[importers[i]] = "export {};"
	}
	initial[root+"/src/after-retry/package.json"] = "{}"
	initial[root+"/src/after-retry-2/package.json"] = "{}"

	fsys := newCountingOverlayFS(initial)
	p := programForCountingFS(t, fsys, root, root+"/entry.js")
	fsys.mu.Lock()
	clear(fsys.reads)
	fsys.mu.Unlock()

	installBarrier := func(targetPkg string) {
		arrived := make(chan struct{})
		var count int
		var barrierMu sync.Mutex
		fsys.mu.Lock()
		fsys.onFileExists = func(path string) {
			if path != targetPkg {
				return
			}
			barrierMu.Lock()
			count++
			if count == workers {
				close(arrived)
			}
			barrierMu.Unlock()
		}
		fsys.onReadFile = func(path string) {
			if path == targetPkg {
				<-arrived
			}
		}
		fsys.mu.Unlock()
	}
	clearBarrier := func() {
		fsys.mu.Lock()
		fsys.onFileExists = nil
		fsys.onReadFile = nil
		fsys.mu.Unlock()
	}

	// 1. Eight concurrent cold requests on a valid manifest read and transform it exactly once.
	installBarrier(depPkg)
	opts := Options{Conditions: []string{"node", "import"}, NodeExports: true}
	var group sync.WaitGroup
	for _, importer := range importers {
		group.Go(func() {
			got := Resolve(p, "dep", importer, opts)
			if got.Error != "" || got.Path != root+"/node_modules/dep/esm.js" {
				t.Errorf("Resolve(dep from %s) = %+v", importer, got)
			}
		})
	}
	group.Wait()
	clearBarrier()
	if reads := fsys.readCount(depPkg); reads != 1 {
		t.Fatalf("concurrent cold dep/package.json ReadFile+transform count = %d, want 1", reads)
	}

	// 2. Eight concurrent cold requests on a failing manifest do not cache failure and succeed on retry.
	fsys.setFailRead(retryPkg, true)
	installBarrier(retryPkg)
	for _, importer := range importers {
		group.Go(func() {
			got := Resolve(p, "retry", importer, Options{})
			if got.Error != "" || got.Path != root+"/node_modules/retry/index.js" {
				t.Errorf("Resolve(retry fallback from %s) = %+v", importer, got)
			}
		})
	}
	group.Wait()
	clearBarrier()

	fsys.mu.Lock()
	readsDuringFailure := fsys.reads[retryPkg]
	fsys.mu.Unlock()
	if readsDuringFailure == 0 {
		t.Fatal("expected ReadFile attempt during concurrent failed read")
	}

	fsys.setFailRead(retryPkg, false)
	retried := Resolve(p, "retry", root+"/src/after-retry/index.js", Options{})
	if retried.Error != "" || retried.Path != root+"/node_modules/retry/main.js" {
		t.Fatalf("retry after failed concurrent read = %+v, want %s/node_modules/retry/main.js", retried, root)
	}
	readsAfterSuccess := fsys.readCount(retryPkg)
	cachedAfterSuccess := Resolve(p, "retry", root+"/src/after-retry-2/index.js", Options{})
	if cachedAfterSuccess.Error != "" || cachedAfterSuccess.Path != root+"/node_modules/retry/main.js" {
		t.Fatalf("cached resolution after retry = %+v", cachedAfterSuccess)
	}
	if reads := fsys.readCount(retryPkg); reads != readsAfterSuccess {
		t.Fatalf("retry/package.json ReadFile count after positive cache = %d, want %d", reads, readsAfterSuccess)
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

func TestMainFieldsDirectoryCachingAndCycleDiagnostics(t *testing.T) {
	t.Parallel()

	const root = "/main-fields-cache"
	initial := map[string]string{
		root + "/src/a.js":               "export {};",
		root + "/src/b.js":               "export {};",
		root + "/src/__import__.js":      "export {};",
		root + "/lib/package.json":       `{"module":"./esm.js","main":"./cjs.js"}`,
		root + "/lib/esm.js":             "export {};",
		root + "/cycle-a/package.json":   `{"main":"../cycle-b"}`,
		root + "/cycle-a/a.js":           "export {};",
		root + "/cycle-a/b.js":           "export {};",
		root + "/cycle-a/__import__.js":  "export {};",
		root + "/cycle-b/package.json":   `{"main":"../cycle-a"}`,
		root + "/cycle-b/index.js":       "export {};",
		root + "/node_modules/dep/index": "export {};",
	}

	fsys := newCountingOverlayFS(initial)
	var fileExistsCalls int
	fsys.onFileExists = func(string) {
		fileExistsCalls++
	}
	p := programForCountingFS(t, fsys, root, root+"/src/a.js")
	fsys.mu.Lock()
	clear(fsys.reads)
	fileExistsCalls = 0
	fsys.mu.Unlock()

	opts := Options{
		MainFields: []MainField{
			{Name: []string{"module"}, ForceRelative: true},
			{Name: []string{"main"}, ForceRelative: true},
		},
	}
	prepared := PrepareOptions(opts)

	// 1. Sibling files share directory cache entries even when MainFields is set.
	first := prepared.Resolve(p, "../lib", root+"/src/a.js")
	if first.Error != "" || first.Path != root+"/lib/esm.js" {
		t.Fatalf("first resolve = %+v, want %s/lib/esm.js", first, root)
	}
	fsys.mu.Lock()
	callsAfterFirst := fileExistsCalls
	readsAfterFirst := fsys.reads[root+"/lib/package.json"]
	fsys.mu.Unlock()
	if callsAfterFirst == 0 || readsAfterFirst == 0 {
		t.Fatalf("expected initial resolution probes: fileExists=%d reads=%d", callsAfterFirst, readsAfterFirst)
	}

	for _, sibling := range []string{root + "/src/b.js", root + "/src/__import__.js"} {
		got := prepared.Resolve(p, "../lib", sibling)
		if got != first {
			t.Fatalf("sibling %s resolve = %+v, want %+v", sibling, got, first)
		}
		// Raw Resolve with identical Options shares the exact same cache entry.
		rawGot := Resolve(p, "../lib", sibling, opts)
		if rawGot != first {
			t.Fatalf("raw Resolve sibling %s = %+v, want %+v", sibling, rawGot, first)
		}
	}
	fsys.mu.Lock()
	callsAfterSiblings := fileExistsCalls
	readsAfterSiblings := fsys.reads[root+"/lib/package.json"]
	fsys.mu.Unlock()
	if callsAfterSiblings != callsAfterFirst || readsAfterSiblings != readsAfterFirst {
		t.Fatalf("sibling MainFields lookups missed directory cache: fileExists %d->%d, reads %d->%d",
			callsAfterFirst, callsAfterSiblings, readsAfterFirst, readsAfterSiblings)
	}

	// 2. Cyclic MainFields diagnostics are identical across a.js, b.js, and
	// __import__.js on both shared cache, fresh cold Programs, and ResolveWithFS.
	cycleOpts := Options{
		MainFields: []MainField{{Name: []string{"main"}, ForceRelative: true}},
	}
	cyclePrepared := PrepareOptions(cycleOpts)
	cycleImporters := []string{
		root + "/cycle-a/a.js",
		root + "/cycle-a/b.js",
		root + "/cycle-a/__import__.js",
	}
	for _, req := range []string{root + "/cycle-a", "../cycle-b"} {
		var want Result
		for i, importer := range cycleImporters {
			coldProg := programForCountingFS(t, fsys, root, importer)
			cold := cyclePrepared.Resolve(coldProg, req, importer)
			if cold.Path != "" || !cold.recursive || cold.Error == "" {
				t.Fatalf("cold cyclic resolve(%q from %s) = %+v, want recursive error", req, importer, cold)
			}
			withFS := cyclePrepared.ResolveWithFS(coldProg, fsys, req, importer)
			if withFS != cold {
				t.Fatalf("ResolveWithFS(%q from %s) = %+v, want %+v", req, importer, withFS, cold)
			}
			shared := cyclePrepared.Resolve(p, req, importer)
			if shared != cold {
				t.Fatalf("shared cyclic resolve(%q from %s) = %+v, want %+v", req, importer, shared, cold)
			}
			if i == 0 {
				want = cold
			} else if cold != want {
				t.Fatalf("cyclic MainFields diagnostic diverged for %q: %s got %+v, %s got %+v",
					req, importer, cold, cycleImporters[0], want)
			}
		}
	}

	// 3. A package-root request whose "main" normalizes back to the package root
	// (e.g. "./.") must NOT false-cycle under NodeMain=true (mainTarget=true
	// suppresses re-reading package.json and resolves index.json), while
	// NodeMain=false must still detect the cycle and terminate cleanly.
	t.Run("self-referencing main with NodeMain vs non-NodeMain", func(t *testing.T) {
		t.Parallel()
		const selfRoot = "/main-self-root"
		selfFiles := map[string]string{
			selfRoot + "/package.json":  `{"main":"./."}`,
			selfRoot + "/index.json":    `{}`,
			selfRoot + "/file.ts":       `export {};`,
			selfRoot + "/sibling.ts":    `export {};`,
			selfRoot + "/__import__.js": `export {};`,
		}
		selfFS := newCountingOverlayFS(selfFiles)
		selfProg := programForCountingFS(t, selfFS, selfRoot, selfRoot+"/file.ts")
		importers := []string{
			selfRoot + "/file.ts",
			selfRoot + "/sibling.ts",
			selfRoot + "/__import__.js",
		}

		nodeMainOpts := PrepareOptions(Options{
			Extensions:       []string{".ts", ".js", ".json"},
			MainFields:       []MainField{{Name: []string{"main"}, ForceRelative: true}},
			NodeMain:         true,
			PreserveSymlinks: true,
		})
		for _, importer := range importers {
			coldProg := programForCountingFS(t, selfFS, selfRoot, importer)
			for _, got := range []Result{
				nodeMainOpts.Resolve(coldProg, selfRoot, importer),
				nodeMainOpts.ResolveWithFS(coldProg, selfFS, selfRoot, importer),
				nodeMainOpts.Resolve(selfProg, selfRoot, importer),
			} {
				if got.Error != "" || got.Path != selfRoot+"/index.json" {
					t.Fatalf("NodeMain=true resolve(%q from %s) = %+v, want %s/index.json", selfRoot, importer, got, selfRoot)
				}
			}
		}

		nonNodeMainOpts := PrepareOptions(Options{
			Extensions:       []string{".ts", ".js", ".json"},
			MainFields:       []MainField{{Name: []string{"main"}, ForceRelative: true}},
			NodeMain:         false,
			PreserveSymlinks: true,
		})
		var wantCycle Result
		for i, importer := range importers {
			coldProg := programForCountingFS(t, selfFS, selfRoot, importer)
			got := nonNodeMainOpts.Resolve(coldProg, selfRoot, importer)
			if got.Path != "" || !got.recursive || got.Error == "" {
				t.Fatalf("NodeMain=false resolve(%q from %s) = %+v, want recursive error", selfRoot, importer, got)
			}
			if i == 0 {
				wantCycle = got
			} else if got != wantCycle {
				t.Fatalf("NodeMain=false cycle diagnostic diverged: %s got %+v, %s got %+v", importer, got, importers[0], wantCycle)
			}
		}
	})
}

func TestOptionsDigestCoversAllFields(t *testing.T) {
	t.Parallel()

	// Guard against adding a field to Options, Alias, or MainField without updating encodeOptionsDigest.
	if got := reflect.TypeFor[Options]().NumField(); got != 19 {
		t.Fatalf("Options has %d fields, update encodeOptionsDigest and this test", got)
	}
	if got := reflect.TypeFor[Alias]().NumField(); got != 4 {
		t.Fatalf("Alias has %d fields, update encodeOptionsDigest and this test", got)
	}
	if got := reflect.TypeFor[MainField]().NumField(); got != 2 {
		t.Fatalf("MainField has %d fields, update encodeOptionsDigest and this test", got)
	}

	base := Options{}
	baseDigest := encodeOptionsDigest(base)

	mutations := []struct {
		name string
		opts Options
	}{
		{"Extensions empty vs nil", Options{Extensions: []string{}}},
		{"Extensions non-empty", Options{Extensions: []string{".ts"}}},
		{"Modules empty vs nil", Options{Modules: []string{}}},
		{"Modules non-empty", Options{Modules: []string{"vendor"}}},
		{"Paths empty vs nil", Options{Paths: []string{}}},
		{"Paths non-empty", Options{Paths: []string{"/a"}}},
		{"Conditions empty vs nil", Options{Conditions: []string{}}},
		{"Conditions non-empty", Options{Conditions: []string{"import"}}},
		{"ExtensionAliases empty vs nil", Options{ExtensionAliases: map[string][]string{}}},
		{"ExtensionAliases key nil slice", Options{ExtensionAliases: map[string][]string{".js": nil}}},
		{"ExtensionAliases key empty slice", Options{ExtensionAliases: map[string][]string{".js": {}}}},
		{"ExtensionAliases non-empty", Options{ExtensionAliases: map[string][]string{".js": {".ts"}}}},
		{"Aliases empty vs nil", Options{Aliases: []Alias{}}},
		{"Aliases Targets nil", Options{Aliases: []Alias{{Name: "a", Targets: nil}}}},
		{"Aliases Targets empty", Options{Aliases: []Alias{{Name: "a", Targets: []string{}}}}},
		{"Aliases non-empty", Options{Aliases: []Alias{{Name: "a", Targets: []string{"b"}}}}},
		{"Aliases OnlyModule", Options{Aliases: []Alias{{Name: "a", Targets: []string{"b"}, OnlyModule: true}}}},
		{"Aliases Ignore", Options{Aliases: []Alias{{Name: "a", Targets: []string{"b"}, Ignore: true}}}},
		{"Fallbacks empty vs nil", Options{Fallbacks: []Alias{}}},
		{"Fallbacks non-empty", Options{Fallbacks: []Alias{{Name: "a", Targets: []string{"b"}}}}},
		{"MainFields empty vs nil", Options{MainFields: []MainField{}}},
		{"MainFields Name nil", Options{MainFields: []MainField{{Name: nil}}}},
		{"MainFields Name empty", Options{MainFields: []MainField{{Name: []string{}}}}},
		{"MainFields non-empty", Options{MainFields: []MainField{{Name: []string{"main"}}}}},
		{"MainFields ForceRelative", Options{MainFields: []MainField{{Name: []string{"main"}, ForceRelative: true}}}},
		{"MainFiles empty vs nil", Options{MainFiles: []string{}}},
		{"MainFiles non-empty", Options{MainFiles: []string{"index"}}},
		{"AliasFields empty vs nil", Options{AliasFields: [][]string{}}},
		{"AliasFields nested nil", Options{AliasFields: [][]string{nil}}},
		{"AliasFields nested empty", Options{AliasFields: [][]string{{}}}},
		{"AliasFields non-empty", Options{AliasFields: [][]string{{"browser"}}}},
		{"FullySpecified", Options{FullySpecified: true}},
		{"IgnoreExports", Options{IgnoreExports: true}},
		{"LiteralPaths", Options{LiteralPaths: true}},
		{"PreserveSymlinks", Options{PreserveSymlinks: true}},
		{"NoDirectory", Options{NoDirectory: true}},
		{"NodeMain", Options{NodeMain: true}},
		{"NodeExports", Options{NodeExports: true}},
		{"AliasPackageTargets", Options{AliasPackageTargets: true}},
		{"NoSelfReference", Options{NoSelfReference: true}},
	}

	seen := map[optionsDigest]string{baseDigest: "base"}
	for _, tc := range mutations {
		d := encodeOptionsDigest(tc.opts)
		if prev, dup := seen[d]; dup {
			t.Errorf("digest collision between %q and %q", prev, tc.name)
		}
		seen[d] = tc.name
	}

	// Map iteration order independence for ExtensionAliases.
	m1 := Options{ExtensionAliases: map[string][]string{".js": {".ts", ".js"}, ".cjs": {".cts"}, ".mjs": {".mts"}}}
	m2 := Options{ExtensionAliases: map[string][]string{".mjs": {".mts"}, ".js": {".ts", ".js"}, ".cjs": {".cts"}}}
	if encodeOptionsDigest(m1) != encodeOptionsDigest(m2) {
		t.Fatal("ExtensionAliases digest depended on map order")
	}
}

func TestPlainRelativeFileFastPathParity(t *testing.T) {
	t.Parallel()

	const root = "/rel-fast-path"
	initial := map[string]string{
		root + "/package.json":                      `{"name":"app","exports":{".":"./src/a.ts"}}`,
		root + "/src/a.ts":                          "export {};",
		root + "/src/package.json":                  `{"name":"nested"}`,
		root + "/src/package.ts":                    "export const pkg = 1;",
		root + "/src/util.ts":                       "export {};",
		root + "/src/util.js":                       "export {};",
		root + "/src/only-ts.ts":                    "export {};",
		root + "/src/only-js.js":                    "export {};",
		root + "/src/exact-no-ext":                  "export {};",
		root + "/src/style.css":                     "body {}",
		root + "/src/types.d.ts":                    "export type T = 1;",
		root + "/src/types.ts":                      "export const t = 1;",
		root + "/src/multi.test.ts":                 "export {};",
		root + "/src/double.ts.js":                  "export {};",
		root + "/src/dir-only/package.json":         `{"main":"./entry.js"}`,
		root + "/src/dir-only/entry.js":             "export {};",
		root + "/src/dir-and-file.js":               "export {};",
		root + "/src/dir-and-file/package.json":     `{"main":"./inner.js"}`,
		root + "/src/dir-and-file/inner.js":         "export {};",
		root + "/src/index.js":                      "export {};",
		root + "/shared/helper.tsx":                 "export {};",
		root + "/node_modules/bad-pkg/package.json": `{invalid`,
		root + "/node_modules/bad-pkg/ok.js":        "export {};",
		root + "/node_modules/bad-pkg/importer.js":  "export {};",
	}

	fsys := newCountingOverlayFS(initial)
	p := programForCountingFS(t, fsys, root, root+"/src/a.ts")

	optionSets := []struct {
		name string
		opts Options
	}{
		{
			name: "default",
			opts: Options{},
		},
		{
			name: "ts-fallback",
			opts: Options{
				Extensions: []string{".ts", ".tsx", ".d.ts", ".js", ".jsx", ".json", ".node"},
				ExtensionAliases: map[string][]string{
					".js": {".ts", ".tsx", ".d.ts", ".js"},
					".ts": {".ts", ".d.ts", ".js"},
				},
				MainFields:          []MainField{{Name: []string{"types"}, ForceRelative: true}, {Name: []string{"main"}, ForceRelative: true}},
				LiteralPaths:        true,
				PreserveSymlinks:    true,
				NodeMain:            true,
				AliasPackageTargets: true,
			},
		},
		{
			name: "fully-specified",
			opts: Options{
				Extensions:       []string{".ts", ".js"},
				ExtensionAliases: map[string][]string{".js": {".ts", ".js"}},
				FullySpecified:   true,
			},
		},
		{
			name: "no-directory",
			opts: Options{
				Extensions:  []string{".js"},
				NoDirectory: true,
			},
		},
		{
			name: "empty-extensions",
			opts: Options{
				Extensions: []string{},
			},
		},
		{
			name: "ts-alias-without-self",
			opts: Options{
				Extensions:          []string{".ts", ".js"},
				ExtensionAliases:    map[string][]string{".ts": {".tsx"}},
				AliasPackageTargets: true,
			},
		},
		{
			name: "non-alias-pkg-targets-js-alias",
			opts: Options{
				Extensions:          []string{".ts", ".js"},
				ExtensionAliases:    map[string][]string{".js": {".ts"}},
				AliasPackageTargets: false,
			},
		},
		{
			name: "json-extension-alias-package-json",
			opts: Options{
				Extensions:       []string{".ts", ".json", ".js"},
				ExtensionAliases: map[string][]string{".json": {".ts", ".json"}},
			},
		},
	}

	requests := []struct {
		importer string
		spec     string
	}{
		{root + "/src/a.ts", "./util"},
		{root + "/src/a.ts", "./util.ts"},
		{root + "/src/a.ts", "./util.js"},
		{root + "/src/a.ts", "./package.json"},
		{root + "/src/a.ts", "./only-ts.js"},
		{root + "/src/a.ts", "./only-ts"},
		{root + "/src/a.ts", "./only-js.js"},
		{root + "/src/a.ts", "./only-js"},
		{root + "/src/a.ts", "./exact-no-ext"},
		{root + "/src/a.ts", "./style.css"},
		{root + "/src/a.ts", "./types.d.ts"},
		{root + "/src/a.ts", "./multi.test.ts"},
		{root + "/src/a.ts", "./double.ts"},
		{root + "/src/a.ts", "./dir-only"},
		{root + "/src/a.ts", "./dir-only/"},
		{root + "/src/a.ts", "./dir-and-file"},
		{root + "/src/a.ts", "./dir-and-file/"},
		{root + "/src/a.ts", "./index"},
		{root + "/src/a.ts", "./index.js"},
		{root + "/src/a.ts", "."},
		{root + "/src/a.ts", ".."},
		{root + "/src/a.ts", "../shared/helper"},
		{root + "/src/a.ts", "../shared/helper.tsx"},
		{root + "/src/a.ts", "./util.js?raw#frag"},
		{root + "/src/a.ts", "./missing"},
		{root + "/src/a.ts", "./missing.ts"},
		{root + "/node_modules/bad-pkg/importer.js", "./ok.js"},
	}

	for _, optSet := range optionSets {
		opts := defaultOptions(optSet.opts)
		for _, req := range requests {
			// Compare full resolver.resolve (which takes the plain relative fast path
			// when eligible) against direct resolver.resolveRequest (slow DefaultResolver).
			fastResolver := nodeResolver{program: p, fileName: req.importer, options: opts}
			gotFast := fastResolver.resolve(req.spec)

			slowResolver := nodeResolver{program: p, fileName: req.importer, options: opts}
			gotSlow := slowResolver.resolveRequest(req.spec)
			if idx := strings.IndexAny(req.spec, "?#"); idx > 0 && !opts.LiteralPaths && gotSlow.Path != "" {
				gotSlow.ResourceSuffix = req.spec[idx:]
			}
			if gotFast != gotSlow {
				t.Errorf("[%s] %q from %s:\n  fast=%+v\n  slow=%+v", optSet.name, req.spec, req.importer, gotFast, gotSlow)
			}
		}
	}

	// Verify fast path does NOT read ancestor package.json on a direct relative hit.
	fsys.mu.Lock()
	clear(fsys.reads)
	fsys.mu.Unlock()
	tsOpts := PrepareOptions(optionSets[1].opts)
	got := tsOpts.Resolve(p, "./only-ts.js", root+"/src/a.ts")
	if got.Error != "" || got.Path != root+"/src/only-ts.ts" {
		t.Fatalf("fast path Resolve(./only-ts.js) = %+v, want %s/src/only-ts.ts", got, root)
	}
	if reads := fsys.readCount(root + "/package.json"); reads != 0 {
		t.Fatalf("plain relative fast path read ancestor package.json %d times, want 0", reads)
	}

	// Verify Realpath vs PreserveSymlinks on real disk symlinks.
	t.Run("symlink realpath parity", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		realFile := filepath.Join(tmpDir, "real.js")
		linkFile := filepath.Join(tmpDir, "link.js")
		importer := filepath.Join(tmpDir, "importer.js")
		if err := os.WriteFile(realFile, []byte("export {};"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(importer, []byte("export {};"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realFile, linkFile); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink unavailable: %v", err)
			}
			t.Fatal(err)
		}
		normDir := tspath.NormalizePath(tmpDir)
		normImporter := tspath.NormalizePath(importer)
		normLink := tspath.NormalizePath(linkFile)
		diskFS := osvfs.FS()
		diskProg := programForCountingFS(t, diskFS, normDir, normImporter)
		wantReal := diskFS.Realpath(tspath.RootedPathFromAbsolute(normLink)).AsString()

		gotResolved := Resolve(diskProg, "./link.js", normImporter, Options{PreserveSymlinks: false})
		if gotResolved.Error != "" || gotResolved.Path != wantReal {
			t.Fatalf("PreserveSymlinks=false: got %+v, want %q", gotResolved, wantReal)
		}
		gotPreserved := Resolve(diskProg, "./link.js", normImporter, Options{PreserveSymlinks: true})
		if gotPreserved.Error != "" || gotPreserved.Path != normLink {
			t.Fatalf("PreserveSymlinks=true: got %+v, want %q", gotPreserved, normLink)
		}
	})
}

type cloningReadFS struct {
	*countingOverlayFS
}

func (f cloningReadFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	text, ok := f.countingOverlayFS.ReadFile(path)
	if !ok {
		return "", false
	}
	return strings.Clone(text), true
}

func TestRootUniverseSharesResolutionCacheWithoutPinningBatchASTs(t *testing.T) {
	t.Parallel()

	const (
		root     = "/stream-resolver"
		bodySize = 32 * 1024
	)
	padding := strings.Repeat("p", bodySize)
	batch1File := root + "/src/batch1.ts"
	batch2File := root + "/src/batch2.ts"
	depPkg := root + "/node_modules/dep/package.json"
	depEntry := root + "/node_modules/dep/esm.js"

	initial := map[string]string{
		root + "/package.json": `{"name":"app"}`,
		depPkg:                 `{"name":"dep","exports":{".":{"import":"./esm.js"}}}`,
		depEntry:               "export const dep = 1;\n",
		batch1File:             fmt.Sprintf("import 'dep';\nimport 'missing-pkg-xyz';\nexport const pad1 = %q;\n", padding),
		batch2File:             fmt.Sprintf("import 'dep';\nimport 'missing-pkg-xyz';\nexport const pad2 = %q;\n", padding),
	}

	countingFS := newCountingOverlayFS(initial)
	fsys := cloningReadFS{countingOverlayFS: countingFS}
	compilerOpts := &core.CompilerOptions{
		NoLib:            core.TSTrue,
		Module:           core.ModuleKindESNext,
		ModuleResolution: core.ModuleResolutionKindBundler,
	}

	opts := Options{Conditions: []string{"node", "import"}, NodeExports: true}
	var (
		weakFile       weak.Pointer[ast.SourceFile]
		weakText       weak.Pointer[byte]
		textBase       uintptr
		textEnd        uintptr
		batch1Dep      Result
		batch1Missing  Result
		fileExistsHits atomic.Int64
	)
	countingFS.mu.Lock()
	countingFS.onFileExists = func(string) { fileExistsHits.Add(1) }
	countingFS.mu.Unlock()

	func() {
		universe, err := program.NewRootUniverse(program.RootUniverseOptions{
			RootFileNames:   []string{batch1File, batch2File},
			Host:            hostfs.CreateCompilerHost(root, fsys),
			CompilerOptions: compilerOpts,
		})
		if err != nil {
			t.Fatalf("NewRootUniverse: %v", err)
		}

		func() {
			batch1, err := program.NewFromRoots(program.RootOptions{
				RootFileNames:   []string{batch1File},
				CompilerOptions: compilerOpts,
				Universe:        universe,
			})
			if err != nil {
				t.Fatalf("batch 1 NewFromRoots: %v", err)
			}
			sf := batch1.GetSourceFile(batch1File)
			if sf == nil {
				t.Fatalf("missing batch 1 source file %s", batch1File)
			}
			imports := sf.Imports()
			if len(imports) != 2 {
				t.Fatalf("expected 2 imports in batch 1, got %d", len(imports))
			}
			// Slice specifiers directly from sf.Text() to prove universe caching
			// detaches keys and Result strings from the completed batch buffer.
			depSpec := imports[0].Text()
			missingSpec := imports[1].Text()
			weakFile = weak.Make(sf)
			txt := sf.Text()
			textBase = uintptr(unsafe.Pointer(unsafe.StringData(txt)))
			textEnd = textBase + uintptr(len(txt))
			weakText = weak.Make(unsafe.StringData(txt))

			countingFS.mu.Lock()
			clear(countingFS.reads)
			countingFS.mu.Unlock()
			fileExistsHits.Store(0)

			batch1Dep = Resolve(batch1, depSpec, batch1File, opts)
			batch1Missing = Resolve(batch1, missingSpec, batch1File, opts)
		}()

		if batch1Dep.Error != "" || batch1Dep.Path != depEntry {
			t.Fatalf("batch 1 Resolve(dep) = %+v, want %q", batch1Dep, depEntry)
		}
		if batch1Missing.Path != "" || batch1Missing.Error == "" {
			t.Fatalf("batch 1 Resolve(missing) = %+v, want unresolved error", batch1Missing)
		}
		if reads := countingFS.readCount(depPkg); reads != 1 {
			t.Fatalf("dep package.json ReadFile count after batch 1 = %d, want 1", reads)
		}

		// Prove batch 1's *ast.SourceFile is reclaimed while the shared
		// RootUniverse stays alive for batch 2.
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if weakFile.Value() == nil {
				break
			}
			runtime.GC()
			time.Sleep(5 * time.Millisecond)
		}
		if weakFile.Value() != nil {
			t.Fatal("RootUniverse resolution cache pinned batch 1 *ast.SourceFile across GC")
		}

		// Batch 2 in the same directory hits the shared RootUniverse resolution
		// cache with zero additional filesystem probes.
		batch2, err := program.NewFromRoots(program.RootOptions{
			RootFileNames:   []string{batch2File},
			CompilerOptions: compilerOpts,
			Universe:        universe,
		})
		if err != nil {
			t.Fatalf("batch 2 NewFromRoots: %v", err)
		}
		countingFS.mu.Lock()
		clear(countingFS.reads)
		countingFS.mu.Unlock()
		fileExistsHits.Store(0)

		gotDep := Resolve(batch2, "dep", batch2File, opts)
		gotMissing := Resolve(batch2, "missing-pkg-xyz", batch2File, opts)
		if gotDep != batch1Dep {
			t.Fatalf("batch 2 Resolve(dep) = %+v, want %+v", gotDep, batch1Dep)
		}
		if gotMissing != batch1Missing {
			t.Fatalf("batch 2 Resolve(missing) = %+v, want %+v", gotMissing, batch1Missing)
		}
		if gotHits := fileExistsHits.Load(); gotHits != 0 {
			t.Fatalf("batch 2 performed %d FileExists probes on cached universe resolutions, want 0", gotHits)
		}
		if reads := countingFS.readCount(depPkg); reads != 0 {
			t.Fatalf("batch 2 re-read dep package.json %d times, want 0", reads)
		}
		runtime.KeepAlive(universe)
	}()

	// Verify neither cached Result aliases batch 1's 32 KiB source text buffer,
	// and once RootUniverse finishes, the raw source buffer itself is reclaimed.
	for _, s := range []string{batch1Dep.Path, batch1Dep.Error, batch1Missing.Path, batch1Missing.Error} {
		if s == "" {
			continue
		}
		ptr := uintptr(unsafe.Pointer(unsafe.StringData(s)))
		if ptr >= textBase && ptr < textEnd {
			t.Fatalf("cached Result string %q aliases batch 1 SourceFile.Text()", s)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if weakText.Value() == nil {
			break
		}
		runtime.GC()
		time.Sleep(5 * time.Millisecond)
	}
	if weakText.Value() != nil {
		t.Fatal("batch 1 32 KiB source text buffer was pinned across GC after RootUniverse dropped")
	}
	runtime.KeepAlive(batch1Dep)
	runtime.KeepAlive(batch1Missing)
}

func BenchmarkResolvePlainRelativeFile(b *testing.B) {
	const root = "/rel-bench"
	initial := map[string]string{
		root + "/entry.ts":      "export {};",
		root + "/src/a.ts":      "export {};",
		root + "/src/target.ts": "export {};",
		root + "/package.json":  `{"name":"app","main":"./entry.ts"}`,
	}
	fsys := newCountingOverlayFS(initial)
	p := programForCountingFS(b, fsys, root, root+"/entry.ts")
	opts := PrepareOptions(Options{
		Extensions: []string{".ts", ".tsx", ".d.ts", ".js", ".jsx", ".json", ".node"},
		ExtensionAliases: map[string][]string{
			".js": {".ts", ".tsx", ".d.ts", ".js"},
			".ts": {".ts", ".d.ts", ".js"},
		},
		MainFields:          []MainField{{Name: []string{"types"}, ForceRelative: true}, {Name: []string{"main"}, ForceRelative: true}},
		LiteralPaths:        true,
		PreserveSymlinks:    true,
		NodeMain:            true,
		AliasPackageTargets: true,
	})

	b.Run("cold-fast-path", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			got := opts.ResolveWithFS(p, fsys, "./target.js", root+"/src/a.ts")
			if got.Error != "" {
				b.Fatal(got.Error)
			}
		}
	})

	b.Run("cold-slow-path-baseline", func(b *testing.B) {
		rawOpts := opts.options
		b.ReportAllocs()
		for b.Loop() {
			r := nodeResolver{program: p, fs: fsys, fileName: root + "/src/__import__.js", options: rawOpts}
			got := r.resolveRequest("./target.js")
			if got.Error != "" {
				b.Fatal(got.Error)
			}
		}
	})

	b.Run("prepared-cache-hit-sibling", func(b *testing.B) {
		if got := opts.Resolve(p, "./target.js", root+"/src/a.ts"); got.Error != "" {
			b.Fatal(got.Error)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			got := opts.Resolve(p, "./target.js", root+"/src/b.ts")
			if got.Error != "" {
				b.Fatal(got.Error)
			}
		}
	})

	b.Run("raw-options-cache-hit", func(b *testing.B) {
		rawOpts := Options{
			Extensions:       []string{".ts", ".tsx", ".d.ts", ".js", ".jsx", ".json", ".node"},
			ExtensionAliases: map[string][]string{".js": {".ts", ".tsx", ".d.ts", ".js"}},
			MainFields:       []MainField{{Name: []string{"main"}, ForceRelative: true}},
		}
		if got := Resolve(p, "./target.js", root+"/src/a.ts", rawOpts); got.Error != "" {
			b.Fatal(got.Error)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			got := Resolve(p, "./target.js", root+"/src/b.ts", rawOpts)
			if got.Error != "" {
				b.Fatal(got.Error)
			}
		}
	})
}

func TestCompiledAliasMatcherParityAndRelativeFastPath(t *testing.T) {
	t.Parallel()

	const root = "/alias-matcher"
	initial := map[string]string{
		root + "/package.json":            `{"name":"app"}`,
		root + "/src/a.ts":                "export {};",
		root + "/src/b.ts":                "export {};",
		root + "/src/local.js":            "export {};",
		root + "/src/only-ts.ts":          "export {};",
		root + "/src/override.js":         "export {};",
		root + "/src/fallback-target.js":  "export {};",
		root + "/src/utils/helper.js":     "export {};",
		root + "/src/ui/Button.js":        "export {};",
		root + "/src/abs-redirected.js":   "export {};",
		root + "/src/dir-only/index.js":   "export {};",
		root + "/shared/pkg.js":           "export {};",
		root + "/shared/wild-matched.js":  "export {};",
		root + "/node_modules/bar/pkg.js": "export {};",
	}

	fsys := newCountingOverlayFS(initial)
	p := programForCountingFS(t, fsys, root, root+"/src/a.ts")

	// 1. Bare aliases (like tsconfig.paths) cannot match relative or absolute paths.
	bareOpts := Options{
		Extensions: []string{".js", ".json", ".node"},
		Aliases: []Alias{
			{Name: "@", Targets: []string{root + "/src"}},
			{Name: "@ui/*", Targets: []string{root + "/src/ui/*"}},
			{Name: "exact-only", Targets: []string{root + "/shared/pkg.js"}, OnlyModule: true},
			{Name: "ignored-pkg", Ignore: true},
			// Overlapping prefix: first matches self-target and continues to second.
			{Name: "overlap", Targets: []string{"overlap/sub"}},
			{Name: "overlap/sub", Targets: []string{root + "/shared/pkg.js"}},
		},
	}
	preparedBare := PrepareOptions(bareOpts)
	if preparedBare.aliases.canMatchRelative || preparedBare.aliases.canMatchAbsolute {
		t.Fatalf("bare aliases unexpectedly flagged canMatchRelative=%v canMatchAbsolute=%v",
			preparedBare.aliases.canMatchRelative, preparedBare.aliases.canMatchAbsolute)
	}
	if !preparedBare.dirInvariant {
		t.Fatal("bare aliases without AliasFields must remain directory-invariant")
	}

	// Verify compiled matcher matches unprepared linear scan across all request shapes.
	bareRequests := []string{
		"./local", "./local.js", "./missing", "./only-ts",
		"@/utils/helper", "@ui/Button", "exact-only", "exact-only/sub",
		"ignored-pkg", "overlap/sub", "overlap/other", "missing-bare",
	}
	for _, req := range bareRequests {
		gotCompiled := preparedBare.ResolveWithFS(p, fsys, req, root+"/src/a.ts")
		rawResolver := nodeResolver{program: p, fs: fsys, fileName: root + "/src/a.ts", options: defaultOptions(bareOpts)}
		gotLinear := rawResolver.resolve(req)
		if gotCompiled != gotLinear {
			t.Errorf("bare request %q:\n  compiled=%+v\n  linear  =%+v", req, gotCompiled, gotLinear)
		}
	}

	// Relative import under bare aliases must take tryResolvePlainRelativeFile
	// (0 package.json reads) and share sibling directory-invariant cache (0 FS hits on b.ts).
	fsys.mu.Lock()
	clear(fsys.reads)
	fsys.mu.Unlock()
	var fileExistsHits atomic.Int64
	fsys.mu.Lock()
	fsys.onFileExists = func(string) { fileExistsHits.Add(1) }
	fsys.mu.Unlock()

	gotA := preparedBare.Resolve(p, "./local", root+"/src/a.ts")
	if gotA.Error != "" || gotA.Path != root+"/src/local.js" {
		t.Fatalf("preparedBare.Resolve(./local from a.ts) = %+v", gotA)
	}
	if reads := fsys.readCount(root + "/package.json"); reads != 0 {
		t.Fatalf("bare-alias relative fast path read package.json %d times, want 0", reads)
	}
	fileExistsHits.Store(0)
	gotB := preparedBare.Resolve(p, "./local", root+"/src/b.ts")
	if gotB != gotA {
		t.Fatalf("sibling b.ts got %+v, want %+v", gotB, gotA)
	}
	if hits := fileExistsHits.Load(); hits != 0 {
		t.Fatalf("sibling b.ts performed %d FileExists probes instead of hitting directory cache", hits)
	}

	// 2. Relative-matching and absolute-matching aliases must still intercept relative imports.
	for _, tc := range []struct {
		name     string
		aliases  []Alias
		request  string
		wantPath string
		wantRel  bool
		wantAbs  bool
	}{
		{
			name:     "exact relative alias",
			aliases:  []Alias{{Name: "./local", Targets: []string{root + "/src/override.js"}}},
			request:  "./local",
			wantPath: root + "/src/override.js",
			wantRel:  true,
		},
		{
			name:     "dot prefix alias",
			aliases:  []Alias{{Name: ".", Targets: []string{root + "/src/utils"}}},
			request:  "./helper",
			wantPath: root + "/src/utils/helper.js",
			wantRel:  true,
		},
		{
			name:     "relative wildcard alias",
			aliases:  []Alias{{Name: "./*", Targets: []string{root + "/shared/*"}}},
			request:  "./pkg",
			wantPath: root + "/shared/pkg.js",
			wantRel:  true,
		},
		{
			name:     "empty-prefix wildcard alias",
			aliases:  []Alias{{Name: "*.raw", Targets: []string{root + "/shared/wild-matched.js"}}},
			request:  "./anything.raw",
			wantPath: root + "/shared/wild-matched.js",
			wantRel:  true,
			wantAbs:  true,
		},
		{
			name:     "rooted absolute file alias",
			aliases:  []Alias{{Name: root + "/src/local.js", Targets: []string{root + "/src/abs-redirected.js"}}},
			request:  "./local",
			wantPath: root + "/src/abs-redirected.js",
			wantAbs:  true,
		},
		{
			name:     "empty prefix alias matches POSIX root",
			aliases:  []Alias{{Name: "", Targets: []string{root + "/src/abs-redirected.js"}}},
			request:  "./local",
			wantPath: "",
			wantAbs:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := Options{Extensions: []string{".js"}, Aliases: tc.aliases}
			prepared := PrepareOptions(opts)
			if prepared.aliases.canMatchRelative != tc.wantRel || prepared.aliases.canMatchAbsolute != tc.wantAbs {
				t.Fatalf("canMatch = (rel=%v, abs=%v), want (rel=%v, abs=%v)",
					prepared.aliases.canMatchRelative, prepared.aliases.canMatchAbsolute, tc.wantRel, tc.wantAbs)
			}
			gotCompiled := prepared.ResolveWithFS(p, fsys, tc.request, root+"/src/a.ts")
			rawResolver := nodeResolver{program: p, fs: fsys, fileName: root + "/src/a.ts", options: defaultOptions(opts)}
			gotLinear := rawResolver.resolve(tc.request)
			if gotCompiled != gotLinear {
				t.Fatalf("compiled=%+v != linear=%+v", gotCompiled, gotLinear)
			}
			if tc.wantPath != "" && gotCompiled.Path != tc.wantPath {
				t.Fatalf("Resolve(%q) = %+v, want %q", tc.request, gotCompiled, tc.wantPath)
			}
		})
	}
}

func TestPlainRelativeFileTerminalMissFastPath(t *testing.T) {
	t.Parallel()

	const root = "/rel-terminal-miss"
	initial := map[string]string{
		root + "/package.json":            `{"name":"app"}`,
		root + "/src/a.ts":                "export {};",
		root + "/src/only-ts.ts":          "export {};",
		root + "/src/dir-only/index.js":   "export {};",
		root + "/src/foo.js.js":           "export {};",
		root + "/src/fallback-target.js":  "export {};",
		root + "/src/ext-alias-target.ts": "export {};",
	}

	fsys := newCountingOverlayFS(initial)
	p := programForCountingFS(t, fsys, root, root+"/src/a.ts")

	optionSets := []struct {
		name string
		opts Options
	}{
		{
			name: "node-default",
			opts: Options{
				Extensions:       []string{".mjs", ".js", ".json", ".node"},
				IgnoreExports:    true,
				LiteralPaths:     true,
				PreserveSymlinks: true,
				MainFields:       []MainField{{Name: []string{"main"}, ForceRelative: true}},
			},
		},
		{
			name: "node-no-directory",
			opts: Options{
				Extensions:  []string{".mjs", ".js", ".json", ".node"},
				NoDirectory: true,
			},
		},
		{
			name: "node-fully-specified",
			opts: Options{
				Extensions:     []string{".mjs", ".js", ".json", ".node"},
				FullySpecified: true,
			},
		},
		{
			name: "node-bare-aliases-and-bare-fallbacks",
			opts: Options{
				Extensions: []string{".mjs", ".js", ".json", ".node"},
				Aliases:    []Alias{{Name: "@", Targets: []string{root + "/src"}}},
				Fallbacks:  []Alias{{Name: "bare-pkg", Targets: []string{root + "/src/fallback-target.js"}}},
			},
		},
		{
			name: "node-relative-fallback",
			opts: Options{
				Extensions: []string{".mjs", ".js", ".json", ".node"},
				Fallbacks:  []Alias{{Name: "./missing", Targets: []string{"./fallback-target.js"}}},
			},
		},
		{
			name: "ts-fallback",
			opts: Options{
				Extensions:          []string{".ts", ".tsx", ".d.ts", ".js", ".jsx", ".json", ".node"},
				ExtensionAliases:    map[string][]string{".js": {".ts", ".tsx", ".d.ts", ".js"}},
				AliasPackageTargets: true,
				PreserveSymlinks:    true,
			},
		},
	}

	requests := []string{
		"./only-ts",
		"./only-ts.js",
		"./missing",
		"./missing.js",
		"./missing.css",
		"./missing-dir/foo",
		"./dir-only",
		"./foo.js",
		"./ext-alias-target.js",
	}

	for _, optSet := range optionSets {
		prepared := PrepareOptions(optSet.opts)
		for _, req := range requests {
			gotFast := prepared.ResolveWithFS(p, fsys, req, root+"/src/a.ts")

			// Compare against slow path without tryResolvePlainRelativeFile.
			slow := nodeResolver{
				program:   p,
				fs:        fsys,
				fileName:  root + "/src/a.ts",
				options:   defaultOptions(optSet.opts),
				aliases:   prepared.aliases,
				fallbacks: prepared.fallbacks,
			}
			gotSlow := slow.resolveRequest(req)
			if gotSlow.Error != "" && len(optSet.opts.Fallbacks) > 0 {
				if fb, matched := slow.matchAliases(req, slow.options.Fallbacks, slow.fallbacks); matched {
					gotSlow = fb
				}
			}
			if gotFast != gotSlow {
				t.Errorf("[%s] %q:\n  fast=%+v\n  slow=%+v", optSet.name, req, gotFast, gotSlow)
			}
		}
	}

	// Verify terminal miss for "./only-ts" and "./only-ts.js" under node-default
	// returns directly from tryResolvePlainRelativeFile without reading package.json.
	nodePrepared := PrepareOptions(optionSets[0].opts)
	for _, req := range []string{"./only-ts", "./only-ts.js", "./missing-dir/foo"} {
		fsys.mu.Lock()
		clear(fsys.reads)
		fsys.mu.Unlock()
		r := nodeResolver{program: p, fs: fsys, fileName: root + "/src/a.ts", options: nodePrepared.options}
		res, ok := r.tryResolvePlainRelativeFile(req)
		if !ok || res.Path != "" || res.Error != "Can't resolve '"+req+"' in '"+root+"/src'" || res.terminal {
			t.Fatalf("tryResolvePlainRelativeFile(%q) = (%+v, %v), want non-terminal miss ok=true", req, res, ok)
		}
		if reads := fsys.readCount(root + "/package.json"); reads != 0 {
			t.Fatalf("terminal miss for %q read package.json %d times, want 0", req, reads)
		}
	}

	// Existing directory "./dir-only" must NOT terminal-miss when NoDirectory=false & FullySpecified=false.
	rDir := nodeResolver{program: p, fs: fsys, fileName: root + "/src/a.ts", options: nodePrepared.options}
	if _, ok := rDir.tryResolvePlainRelativeFile("./dir-only"); ok {
		t.Fatal("existing directory ./dir-only unexpectedly returned ok=true from tryResolvePlainRelativeFile")
	}
	// With NoDirectory=true, "./dir-only" MUST terminal-miss directly.
	noDirPrepared := PrepareOptions(optionSets[1].opts)
	rNoDir := nodeResolver{program: p, fs: fsys, fileName: root + "/src/a.ts", options: noDirPrepared.options}
	if res, ok := rNoDir.tryResolvePlainRelativeFile("./dir-only"); !ok || res.Error == "" {
		t.Fatalf("NoDirectory ./dir-only = (%+v, %v), want terminal miss ok=true", res, ok)
	}
}

func TestPreparedOptionsRawOptions(t *testing.T) {
	t.Parallel()

	const root = "/raw-options"
	fsys := newCountingOverlayFS(map[string]string{
		root + "/entry.js":      "export {};",
		root + "/dir/index.js":  "export {};",
		root + "/item.ts":       "export {};",
		root + "/item.js":       "export {};",
		root + "/alt/mapped.js": "export {};",
	})
	p := programForCountingFS(t, fsys, root, root+"/entry.js")

	if got := (*PreparedOptions)(nil).RawOptions(); !reflect.DeepEqual(got, Options{}) {
		t.Fatalf("nil RawOptions() = %#v, want zero Options", got)
	}

	prepared := PrepareOptions(Options{
		Extensions:       []string{".js"},
		ExtensionAliases: map[string][]string{".js": {".js"}},
	})
	raw := prepared.RawOptions()
	if raw.Modules != nil || raw.Conditions != nil {
		t.Fatalf("RawOptions() unexpectedly populated defaults: modules=%v conditions=%v", raw.Modules, raw.Conditions)
	}
	if got := prepared.Resolve(p, "./dir", root+"/entry.js"); got.Path != root+"/dir/index.js" {
		t.Fatalf("prepared.Resolve(./dir) = %+v", got)
	}

	// Modifying a derived copy of RawOptions must not affect the original snapshot.
	mutatedBool := raw
	mutatedBool.NoDirectory = true
	if got := Resolve(p, "./dir", root+"/entry.js", mutatedBool); got.Error == "" {
		t.Fatalf("mutated NoDirectory unexpectedly resolved %+v", got)
	}
	if got := prepared.Resolve(p, "./dir", root+"/entry.js"); got.Path != root+"/dir/index.js" {
		t.Fatalf("original prepared snapshot changed after modifying copy: %+v", got)
	}

	mutatedSlice := raw
	mutatedSlice.Extensions = []string{".ts"}
	if got := PrepareOptions(mutatedSlice).Resolve(p, "./item", root+"/entry.js"); got.Path != root+"/item.ts" {
		t.Fatalf("derived Extensions Resolve(./item) = %+v, want item.ts", got)
	}

	mutatedMap := raw
	mutatedMap.ExtensionAliases = map[string][]string{".js": {".ts"}}
	if got := PrepareOptions(mutatedMap).Resolve(p, "./item.js", root+"/entry.js"); got.Path != root+"/item.ts" {
		t.Fatalf("derived ExtensionAliases Resolve(./item.js) = %+v, want item.ts", got)
	}
}

func TestResolveSharedFSCacheAcrossProgramsAndRelativePathsIsolation(t *testing.T) {
	t.Parallel()

	const repo = "/shared-fs-repo"
	var fileExistsCalls, readFileCalls atomic.Int64
	fs := newCountingOverlayFS(map[string]string{
		repo + "/shared/node_modules/dep/package.json": `{"name":"dep","main":"./index.js"}`,
		repo + "/shared/node_modules/dep/index.js":     "export const dep = 1;\n",
		repo + "/shared/src/entry.js":                  "import 'dep';\n",
		repo + "/packages/a/lib/helper.js":             "export const fromA = true;\n",
		repo + "/packages/b/lib/helper.js":             "export const fromB = true;\n",
	})
	fs.onFileExists = func(string) { fileExistsCalls.Add(1) }
	fs.onReadFile = func(string) { readFileCalls.Add(1) }

	shared := program.NewSharedFSCache()
	progA, err := program.NewFromRoots(program.RootOptions{
		Host:            hostfs.CreateCompilerHost(repo+"/packages/a", fs),
		CompilerOptions: &core.CompilerOptions{},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	progB, err := program.NewFromRoots(program.RootOptions{
		Host:            hostfs.CreateCompilerHost(repo+"/packages/b", fs),
		CompilerOptions: &core.CompilerOptions{},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	progA = progA.WithSharedFSCache(shared)
	progB = progB.WithSharedFSCache(shared)

	prepared := PrepareOptions(Options{
		Extensions: []string{".js"},
		MainFields: []MainField{{Name: []string{"main"}, ForceRelative: true}},
	})
	importer := repo + "/shared/src/entry.js"
	resA := prepared.Resolve(progA, "dep", importer)
	if resA.Error != "" || resA.Path != repo+"/shared/node_modules/dep/index.js" {
		t.Fatalf("progA Resolve(dep) = %+v", resA)
	}
	fileChecksAfterA := fileExistsCalls.Load()
	readCallsAfterA := readFileCalls.Load()

	var tracker program.ExternalReadTracker
	trackedB := progB.WithExternalReadTracker(&tracker)
	resB := prepared.Resolve(trackedB, "dep", importer)
	if resB != resA {
		t.Fatalf("progB Resolve(dep) = %+v, want %+v", resB, resA)
	}
	if !tracker.ObservedExternalFS() {
		t.Fatal("SharedFSCache hit on progB did not propagate ObservedExternalFS")
	}
	if fileExistsCalls.Load() != fileChecksAfterA || readFileCalls.Load() != readCallsAfterA {
		t.Fatalf("progB performed extra VFS probes on warm SharedFSCache hit (file:%d->%d read:%d->%d)",
			fileChecksAfterA, fileExistsCalls.Load(),
			readCallsAfterA, readFileCalls.Load())
	}

	// Options with relative Paths must remain isolated per Program.CurrentDirectory.
	relPathOpts := PrepareOptions(Options{
		Extensions: []string{".js"},
		Paths:      []string{"lib"},
	})
	relA := relPathOpts.Resolve(progA, "./helper", importer)
	relB := relPathOpts.Resolve(progB, "./helper", importer)
	if relA.Error != "" || relA.Path != repo+"/packages/a/lib/helper.js" {
		t.Fatalf("progA relative Paths Resolve = %+v, want packages/a/lib/helper.js", relA)
	}
	if relB.Error != "" || relB.Path != repo+"/packages/b/lib/helper.js" {
		t.Fatalf("progB relative Paths Resolve = %+v, want packages/b/lib/helper.js", relB)
	}
}

func TestTransformPackageJSONStrictAllowlistAndPeerDepsBypass(t *testing.T) {
	t.Parallel()

	// 1. Strict 5-key allowlist strips non-runtime fields and omits name when exports is absent.
	largeWithoutExports := `{
		"name": "big-pkg",
		"version": "1.2.3",
		"type": "module",
		"main": "./dist/index.js",
		"types": "./dist/index.d.ts",
		"typings": "./dist/index.d.ts",
		"typesVersions": {"*": {"*": ["./ts/*"]}},
		"dependencies": {"a": "^1.0.0", "b": "^2.0.0"},
		"devDependencies": {"c": "^3.0.0"},
		"peerDependencies": {"peer-a": "^1.0.0", "peer-b": "^2.0.0"},
		"scripts": {"build": "tsc", "test": "vitest"},
		"imports": {"#internal": "./src/internal.js"}
	}`
	pkgNoExp := transformPackageJSON(largeWithoutExports, Options{Conditions: []string{"node", "import"}})
	if pkgNoExp.invalid || !pkgNoExp.hasName || pkgNoExp.name != "big-pkg" || pkgNoExp.hasExports || pkgNoExp.imports == nil {
		t.Fatalf("unexpected metadata without exports: %+v", pkgNoExp)
	}
	var decodedNoExp map[string]any
	if err := json.Unmarshal([]byte(pkgNoExp.text), &decodedNoExp); err != nil {
		t.Fatalf("transformed text invalid JSON: %v (%s)", err, pkgNoExp.text)
	}
	for _, stripped := range []string{"name", "version", "types", "typings", "typesVersions", "dependencies", "devDependencies", "peerDependencies", "scripts"} {
		if _, present := decodedNoExp[stripped]; present {
			t.Errorf("expected key %q to be stripped when exports is absent, got %s", stripped, pkgNoExp.text)
		}
	}
	for _, kept := range []string{"type", "main", "imports"} {
		if _, present := decodedNoExp[kept]; !present {
			t.Errorf("expected key %q to be kept, got %s", kept, pkgNoExp.text)
		}
	}

	// 2. When exports is active, name IS kept so self-reference resolution works.
	largeWithExports := `{
		"name": "self-pkg",
		"version": "2.0.0",
		"type": "module",
		"exports": {".": {"import": "./esm.js", "default": "./cjs.js"}},
		"peerDependencies": {"peer-a": "^1.0.0"},
		"dependencies": {"a": "^1.0.0"}
	}`
	pkgWithExp := transformPackageJSON(largeWithExports, Options{Conditions: []string{"node", "import"}})
	if !pkgWithExp.hasExports || !pkgWithExp.hasName || pkgWithExp.name != "self-pkg" {
		t.Fatalf("unexpected metadata with exports: %+v", pkgWithExp)
	}
	var decodedWithExp map[string]any
	if err := json.Unmarshal([]byte(pkgWithExp.text), &decodedWithExp); err != nil {
		t.Fatalf("transformed text invalid JSON: %v", err)
	}
	if decodedWithExp["name"] != "self-pkg" {
		t.Fatalf("expected name to be kept when exports is present, got %s", pkgWithExp.text)
	}
	if _, present := decodedWithExp["peerDependencies"]; present {
		t.Fatalf("expected peerDependencies to be stripped, got %s", pkgWithExp.text)
	}
	if _, present := decodedWithExp["version"]; present {
		t.Fatalf("expected version to be stripped, got %s", pkgWithExp.text)
	}

	// 3. IgnoreExports strips exports, imports, and name (since hasExports=false).
	pkgIgnored := transformPackageJSON(largeWithExports, Options{IgnoreExports: true, MainFields: []MainField{{Name: []string{"main"}, ForceRelative: true}}})
	if pkgIgnored.hasExports || !pkgIgnored.hasName || pkgIgnored.name != "self-pkg" {
		t.Fatalf("unexpected IgnoreExports metadata: %+v", pkgIgnored)
	}
	var decodedIgnored map[string]any
	if err := json.Unmarshal([]byte(pkgIgnored.text), &decodedIgnored); err != nil {
		t.Fatalf("IgnoreExports transformed JSON invalid: %v", err)
	}
	for _, stripped := range []string{"exports", "imports", "name", "version", "peerDependencies", "dependencies"} {
		if _, present := decodedIgnored[stripped]; present {
			t.Errorf("IgnoreExports: expected %q stripped, got %s", stripped, pkgIgnored.text)
		}
	}
	if _, present := decodedIgnored["main"]; !present {
		t.Errorf("IgnoreExports with MainFields: expected synthetic main, got %s", pkgIgnored.text)
	}

	// 4. Invalid JSON detection remains intact.
	if inv := transformPackageJSON(`{"name": "broken"`, Options{}); !inv.invalid {
		t.Fatalf("expected invalid=true for malformed JSON, got %+v", inv)
	}

	// 5. End-to-end Resolve does NOT read peerDependencies' package.json files.
	const root = "/allowlist-peer-deps"
	peerPkg := root + "/node_modules/peer-dep/package.json"
	fsys := newCountingOverlayFS(map[string]string{
		root + "/entry.js":                       "export {};",
		root + "/package.json":                   largeWithExports,
		root + "/esm.js":                         "export {};",
		root + "/node_modules/dep/package.json":  `{"name":"dep","version":"1.0.0","main":"./index.js","peerDependencies":{"peer-dep":"^1.0.0"}}`,
		root + "/node_modules/dep/index.js":      "export {};",
		peerPkg:                                  `{"name":"peer-dep","version":"1.0.0","main":"./index.js"}`,
		root + "/node_modules/peer-dep/index.js": "export {};",
	})
	p := programForCountingFS(t, fsys, root, root+"/entry.js")
	fsys.mu.Lock()
	clear(fsys.reads)
	fsys.mu.Unlock()

	if got := Resolve(p, "dep", root+"/entry.js", Options{}); got.Error != "" || got.Path != root+"/node_modules/dep/index.js" {
		t.Fatalf("Resolve(dep) = %+v", got)
	}
	if reads := fsys.readCount(peerPkg); reads != 0 {
		t.Fatalf("peer-dep/package.json was read %d times, want 0 (version/peerDependencies must be stripped)", reads)
	}
	// Self-reference with active exports still resolves cleanly!
	if got := Resolve(p, "self-pkg", root+"/entry.js", Options{Conditions: []string{"node", "import"}}); got.Error != "" || got.Path != root+"/esm.js" {
		t.Fatalf("Resolve(self-pkg) = %+v, want %s/esm.js", got, root)
	}
}

func TestBareSpecifierBoundaryCanonicalizationParityAndErrors(t *testing.T) {
	t.Parallel()

	const root = "/bare-boundary"
	files := map[string]string{
		root + "/package.json":                                   `{"name":"root-app","exports":{".":"./root-entry.js"}}`,
		root + "/root-entry.js":                                  "export {};",
		root + "/entry.js":                                       "export {};",
		root + "/node_modules/dep/package.json":                  `{"name":"dep","main":"./root-dep.js"}`,
		root + "/node_modules/dep/root-dep.js":                   "export {};",
		root + "/node_modules/only-cjs/index.js":                 "module.exports = {};",
		root + "/node_modules/blocked/package.json":              `{"name":"blocked","exports":{".":"./index.js"}}`,
		root + "/node_modules/blocked/index.js":                  "export {};",
		root + "/vendor/vendor-pkg/index.js":                     "export {};",
		root + "/custom-abs/abs-pkg/index.js":                    "export {};",
		root + "/packages/sub/package.json":                      `{"name":"sub-app","exports":{".":"./sub-entry.js"}}`,
		root + "/packages/sub/sub-entry.js":                      "export {};",
		root + "/packages/sub/src/deep/file.js":                  "export {};",
		root + "/packages/shadow/node_modules/dep/package.json":  `{"name":"dep","main":"./shadow-dep.js"}`,
		root + "/packages/shadow/node_modules/dep/shadow-dep.js": "export {};",
		root + "/packages/shadow/src/deep/file.js":               "export {};",
		root + "/packages/bad-pkg/package.json":                  `{not-valid-json`,
		root + "/packages/bad-pkg/src/deep/file.js":              "export {};",
		root + "/packages/nested-dir/dep/index.js":               "export {};",
		root + "/packages/nested-dir/file.js":                    "export {};",
		root + "/node_modules/dep/sub/deep/importer.js":          "export {};",
		root + "/src/a/b/c/file.js":                              "export {};",
		root + "/src/x/y/z/file.js":                              "export {};",
		root + "/src/aliased/target.js":                          "export {};",
		root + "/alt/modules/multi-pkg/index.js":                 "export {};",
	}

	fsys := newCountingOverlayFS(files)
	p := programForCountingFS(t, fsys, root, root+"/entry.js")

	optionSets := []struct {
		name string
		opts Options
	}{
		{"default", Options{}},
		{"fully-specified", Options{FullySpecified: true, Conditions: []string{"node", "import"}}},
		{"no-self-reference", Options{NoSelfReference: true, Conditions: []string{"node", "import"}}},
		{"no-directory", Options{NoDirectory: true}},
		{"custom-vendor-module", Options{Modules: []string{"vendor", "node_modules"}}},
		{"custom-abs-module", Options{Modules: []string{root + "/custom-abs", "node_modules"}}},
		{"empty-modules", Options{Modules: []string{}}},
		{"multi-segment-modules-bypass", Options{Modules: []string{"alt/modules", "node_modules"}}},
		{"bare-tsconfig-aliases", Options{
			Extensions: []string{".js"},
			Aliases:    []Alias{{Name: "@app", Targets: []string{root + "/src/aliased"}}},
		}},
		{"literal-paths", Options{LiteralPaths: true}},
	}

	importers := []string{
		root + "/src/a/b/c/file.js",
		root + "/src/x/y/z/file.js",
		root + "/packages/sub/src/deep/file.js",
		root + "/packages/shadow/src/deep/file.js",
		root + "/packages/bad-pkg/src/deep/file.js",
		root + "/packages/nested-dir/file.js",
		root + "/node_modules/dep/sub/deep/importer.js",
		root + "/entry.js",
	}

	specs := []string{
		"dep",
		"dep?query=1",
		"root-app",
		"sub-app",
		"only-cjs",
		"blocked/private",
		"missing-pkg",
		"missing-pkg?raw",
		"vendor-pkg",
		"abs-pkg",
		"multi-pkg",
		"@app/target",
		"@app/missing",
	}

	for _, optSet := range optionSets {
		prepared := PrepareOptions(optSet.opts)
		for _, importer := range importers {
			for _, spec := range specs {
				gotCached := prepared.Resolve(p, spec, importer)
				gotRaw := Resolve(p, spec, importer, optSet.opts)
				// Reference: uncached ResolveWithFS runs without boundary canonicalization.
				want := prepared.ResolveWithFS(p, fsys, spec, importer)
				if gotCached != want {
					t.Errorf("[%s] Prepared.Resolve(%q from %s):\n  got =%+v\n  want=%+v", optSet.name, spec, importer, gotCached, want)
				}
				if gotRaw != want {
					t.Errorf("[%s] Resolve(%q from %s):\n  got =%+v\n  want=%+v", optSet.name, spec, importer, gotRaw, want)
				}
			}
		}
	}

	// Verify exact "Can't resolve '<name>' in '<base>'" error text across distinct subdirectories!
	missingA := Resolve(p, "totally-absent", root+"/src/a/b/c/file.js", Options{})
	missingB := Resolve(p, "totally-absent", root+"/src/x/y/z/file.js", Options{})
	wantErrA := "Can't resolve 'totally-absent' in '" + root + "/src/a/b/c'"
	wantErrB := "Can't resolve 'totally-absent' in '" + root + "/src/x/y/z'"
	if missingA.Error != wantErrA {
		t.Fatalf("missingA.Error = %q, want %q", missingA.Error, wantErrA)
	}
	if missingB.Error != wantErrB {
		t.Fatalf("missingB.Error = %q, want %q", missingB.Error, wantErrB)
	}

	// Verify 32 deeply nested subdirectories share ONE resolution (zero extra dep/package.json probes).
	const dirCount = 32
	deepFiles := map[string]string{
		root + "/package.json":                  `{"name":"bench-app"}`,
		root + "/entry.js":                      "export {};",
		root + "/node_modules/dep/package.json": `{"name":"dep","main":"./index.js"}`,
		root + "/node_modules/dep/index.js":     "export {};",
	}
	deepImporters := make([]string, dirCount)
	for i := range dirCount {
		deepImporters[i] = fmt.Sprintf("%s/src/mod%d/sub/index.js", root, i)
		deepFiles[deepImporters[i]] = "export {};"
	}
	deepFS := newCountingOverlayFS(deepFiles)
	deepProg := programForCountingFS(t, deepFS, root, root+"/entry.js")
	deepOpts := PrepareOptions(Options{
		Extensions: []string{".js"},
		Aliases:    []Alias{{Name: "@alias", Targets: []string{root + "/src"}}},
	})
	var depExistsCount atomic.Int64
	deepFS.mu.Lock()
	clear(deepFS.reads)
	deepFS.onFileExists = func(p string) {
		if p == root+"/node_modules/dep/index.js" {
			depExistsCount.Add(1)
		}
	}
	deepFS.mu.Unlock()

	for _, importer := range deepImporters {
		got := deepOpts.Resolve(deepProg, "dep", importer)
		if got.Error != "" || got.Path != root+"/node_modules/dep/index.js" {
			t.Fatalf("deepOpts.Resolve(dep from %s) = %+v", importer, got)
		}
	}
	if hits := depExistsCount.Load(); hits != 1 {
		t.Fatalf("dep/index.js FileExists count across %d subdirectories = %d, want 1", dirCount, hits)
	}
	if reads := deepFS.readCount(root + "/node_modules/dep/package.json"); reads != 1 {
		t.Fatalf("dep/package.json ReadFile count across %d subdirectories = %d, want 1", dirCount, reads)
	}
}

func TestBareSpecifierRelativeDirectoryWithResourceSuffixParity(t *testing.T) {
	t.Parallel()

	const root = "/rel-dir-suffix"
	importer := root + "/src/sub/main.js"

	t.Run("resolves local index files from importing directory", func(t *testing.T) {
		t.Parallel()

		fsys := newCountingOverlayFS(map[string]string{
			root + "/package.json":     `{}`,
			root + "/src/sub/main.js":  "require('.?raw'); require('..#part');",
			root + "/src/sub/index.js": "module.exports = 'sub';",
			root + "/src/index.js":     "module.exports = 'src';",
			root + "/index.js":         "module.exports = 'root';",
		})
		p := programForCountingFS(t, fsys, root, importer)
		opts := Options{}
		prepared := PrepareOptions(opts)

		cases := []struct {
			spec       string
			wantPath   string
			wantSuffix string
		}{
			{".?raw", root + "/src/sub/index.js", "?raw"},
			{"..#part", root + "/src/index.js", "#part"},
		}
		for _, tc := range cases {
			want := prepared.ResolveWithFS(p, fsys, tc.spec, importer)
			got := Resolve(p, tc.spec, importer, opts)
			gotPrepared := prepared.Resolve(p, tc.spec, importer)
			if want.Error != "" || want.Path != tc.wantPath || want.ResourceSuffix != tc.wantSuffix {
				t.Fatalf("ResolveWithFS(%q) = %+v, want Path=%q ResourceSuffix=%q", tc.spec, want, tc.wantPath, tc.wantSuffix)
			}
			if got != want {
				t.Errorf("Resolve(%q) = %+v, want %+v", tc.spec, got, want)
			}
			if gotPrepared != want {
				t.Errorf("Prepared.Resolve(%q) = %+v, want %+v", tc.spec, gotPrepared, want)
			}
		}
	})

	t.Run("does not match root index when local index is absent", func(t *testing.T) {
		t.Parallel()

		fsys := newCountingOverlayFS(map[string]string{
			root + "/package.json":    `{}`,
			root + "/src/sub/main.js": "require('.?raw'); require('..#part');",
			root + "/index.js":        "module.exports = 'root';",
		})
		p := programForCountingFS(t, fsys, root, importer)
		opts := Options{}
		prepared := PrepareOptions(opts)

		for _, spec := range []string{".?raw", "..#part"} {
			want := prepared.ResolveWithFS(p, fsys, spec, importer)
			got := Resolve(p, spec, importer, opts)
			gotPrepared := prepared.Resolve(p, spec, importer)
			wantErr := "Can't resolve '" + spec + "' in '" + root + "/src/sub'"
			if want.Path != "" || want.Error != wantErr {
				t.Fatalf("ResolveWithFS(%q) = %+v, want error %q", spec, want, wantErr)
			}
			if got != want {
				t.Errorf("Resolve(%q) = %+v, want %+v", spec, got, want)
			}
			if gotPrepared != want {
				t.Errorf("Prepared.Resolve(%q) = %+v, want %+v", spec, gotPrepared, want)
			}
		}
	})

	t.Run("literal paths parity", func(t *testing.T) {
		t.Parallel()

		fsys := newCountingOverlayFS(map[string]string{
			root + "/package.json":                `{}`,
			root + "/src/sub/main.js":             "require('.?raw');",
			root + "/src/sub/index.js":            "module.exports = 'sub';",
			root + "/node_modules/.?raw/index.js": "module.exports = 'pkg';",
		})
		p := programForCountingFS(t, fsys, root, importer)
		opts := Options{LiteralPaths: true}
		prepared := PrepareOptions(opts)

		want := prepared.ResolveWithFS(p, fsys, ".?raw", importer)
		got := Resolve(p, ".?raw", importer, opts)
		gotPrepared := prepared.Resolve(p, ".?raw", importer)
		if want.Error != "" || want.Path != root+"/node_modules/.?raw/index.js" {
			t.Fatalf("LiteralPaths ResolveWithFS(.?raw) = %+v", want)
		}
		if got != want || gotPrepared != want {
			t.Fatalf("LiteralPaths mismatch: got=%+v prepared=%+v want=%+v", got, gotPrepared, want)
		}
	})
}

func BenchmarkTransformPackageJSONLargeManifest(b *testing.B) {
	var deps strings.Builder
	deps.WriteString(`{"name":"large-pkg","version":"1.2.3","type":"module","main":"./dist/index.js","exports":{".":{"import":"./dist/esm.js","require":"./dist/cjs.js"}},"peerDependencies":{"react":"^18.0.0","react-dom":"^18.0.0"},"dependencies":{`)
	for i := range 80 {
		if i > 0 {
			deps.WriteByte(',')
		}
		fmt.Fprintf(&deps, `"dep-%02d":"^1.%d.0"`, i, i)
	}
	deps.WriteString(`},"devDependencies":{`)
	for i := range 80 {
		if i > 0 {
			deps.WriteByte(',')
		}
		fmt.Fprintf(&deps, `"dev-dep-%02d":"^2.%d.0"`, i, i)
	}
	deps.WriteString(`},"scripts":{"build":"tsc","test":"vitest","lint":"rslint"}}`)
	manifest := deps.String()
	opts := Options{Conditions: []string{"node", "import"}}

	b.ReportAllocs()
	for b.Loop() {
		pkg := transformPackageJSON(manifest, opts)
		if pkg.invalid || !pkg.hasExports {
			b.Fatal("unexpected transformPackageJSON failure")
		}
	}
}

func BenchmarkResolveBareSpecifierCrossSubdir(b *testing.B) {
	const root = "/bare-bench"
	const dirs = 64
	initial := map[string]string{
		root + "/entry.js":                      "export {};",
		root + "/package.json":                  `{"name":"app","version":"1.0.0","dependencies":{"dep":"^1.0.0"}}`,
		root + "/node_modules/dep/package.json": `{"name":"dep","version":"1.0.0","peerDependencies":{"peer":"^1.0.0"},"exports":{".":{"import":"./esm.js","require":"./cjs.js"}}}`,
		root + "/node_modules/dep/esm.js":       "export {};",
		root + "/node_modules/dep/cjs.js":       "module.exports = {};",
	}
	importers := make([]string, dirs)
	for i := range dirs {
		importers[i] = fmt.Sprintf("%s/src/feature%d/sub/index.js", root, i)
		initial[importers[i]] = "export {};"
	}
	fsys := newCountingOverlayFS(initial)
	opts := PrepareOptions(Options{Conditions: []string{"node", "import"}, NodeExports: true})

	b.Run("boundary-canonicalized-Resolve", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			b.StopTimer()
			p := programForCountingFS(b, fsys, root, root+"/entry.js")
			b.StartTimer()
			for _, importer := range importers {
				if got := opts.Resolve(p, "dep", importer); got.Error != "" {
					b.Fatal(got.Error)
				}
			}
		}
	})

	b.Run("baseline-ResolveWithFS", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			b.StopTimer()
			p := programForCountingFS(b, fsys, root, root+"/entry.js")
			b.StartTimer()
			for _, importer := range importers {
				if got := opts.ResolveWithFS(p, fsys, "dep", importer); got.Error != "" {
					b.Fatal(got.Error)
				}
			}
		}
	})
}

func TestPackageJSONCachePanicDoesNotPoison(t *testing.T) {
	t.Parallel()

	const root = "/pkg-json-panic"
	pkgPath := root + "/node_modules/dep/package.json"
	fsys := newCountingOverlayFS(map[string]string{
		root + "/entry.js":                  `import "dep";`,
		pkgPath:                             `{"name":"dep","exports":{".":"./index.js"}}`,
		root + "/node_modules/dep/index.js": `export const ok = true;`,
	})
	p := programForCountingFS(t, fsys, root, root+"/entry.js")

	started := make(chan struct{})
	release := make(chan struct{})
	var panicked atomic.Bool
	fsys.onReadFile = func(path string) {
		if path == pkgPath && panicked.CompareAndSwap(false, true) {
			close(started)
			<-release
			panic("transient package.json read panic")
		}
	}

	opts := PrepareOptions(Options{Conditions: []string{"node", "import"}, NodeExports: true})

	var winnerRecovered any
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() { winnerRecovered = recover() }()
		_ = opts.Resolve(p, "dep", root+"/entry.js")
	})
	<-started

	const waiters = 4
	results := make([]Result, waiters)
	var entered atomic.Int32
	ready := make(chan struct{})
	for i := range waiters {
		wg.Go(func() {
			if entered.Add(1) == waiters {
				close(ready)
			}
			results[i] = opts.Resolve(p, "dep", root+"/entry.js")
		})
	}
	<-ready
	close(release)
	wg.Wait()

	if winnerRecovered != "transient package.json read panic" {
		t.Fatalf("winner recovered = %#v, want transient package.json read panic", winnerRecovered)
	}
	wantPath := root + "/node_modules/dep/index.js"
	for i, res := range results {
		if res.Error != "" || res.Path != wantPath {
			t.Fatalf("waiter %d got (%q, err=%q), want (%q, empty err)", i, res.Path, res.Error, wantPath)
		}
	}
	// Subsequent lookup hits the now-cached entry cleanly.
	if res := opts.Resolve(p, "dep", root+"/entry.js"); res.Error != "" || res.Path != wantPath {
		t.Fatalf("subsequent Resolve got (%q, err=%q), want (%q, empty err)", res.Path, res.Error, wantPath)
	}
}
