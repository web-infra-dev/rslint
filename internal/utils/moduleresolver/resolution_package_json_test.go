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
	existsProbes map[string]int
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
		FS:           base,
		base:         base,
		files:        cloned,
		overlay:      hostfs.NewOverlayVFS(base, cloned),
		reads:        make(map[string]int),
		existsProbes: make(map[string]int),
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

func (f *countingOverlayFS) existsCount(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.existsProbes[tspath.NormalizePath(path)]
}

func (f *countingOverlayFS) currentOverlay() vfs.FS {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.overlay
}

func (f *countingOverlayFS) FileExists(path tspath.RootedFilePath) bool {
	norm := tspath.NormalizePath(path.AsString())
	f.mu.Lock()
	f.existsProbes[norm]++
	hook := f.onFileExists
	overlay := f.overlay
	f.mu.Unlock()
	exists := overlay.FileExists(path)
	if hook != nil {
		hook(norm)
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
		importers[i] = fmt.Sprintf("%s/src/worker%d/index.js", root, i)
		initial[importers[i]] = "export {};"
	}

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

func TestResolveSameDirectoryCacheSharingAndExternalTracking(t *testing.T) {
	t.Parallel()

	const root = "/same-dir-cache"
	depTarget := root + "/node_modules/dep/module.js"
	browserTarget := root + "/src/browser-target.js"
	fallbackTarget := root + "/src/fallback-target.js"

	initial := map[string]string{
		root + "/entry.js":                      "export {};",
		root + "/package.json":                  `{"name":"app","browser":{"mapped-pkg":"./src/browser-target.js"}}`,
		root + "/node_modules/dep/package.json": `{"name":"dep","module":"./module.js","main":"./main.js"}`,
		depTarget:                               "export {};",
		root + "/node_modules/dep/main.js":      "export {};",
		browserTarget:                           "export {};",
		fallbackTarget:                          "export {};",
		root + "/cycle/package.json":            `{"browser":{"x":"y","y":"x"}}`,
		root + "/cycle/a.js":                    "export {};",
		root + "/cycle/b.js":                    "export {};",
		root + "/cycle/__import__.js":           "export {};",
		root + "/cycle/__import__.js/nested.js": "export {};",
	}
	const siblings = 16
	importers := make([]string, siblings)
	for i := range importers {
		importers[i] = fmt.Sprintf("%s/src/file%d.js", root, i)
		initial[importers[i]] = "export {};"
	}

	fsys := newCountingOverlayFS(initial)
	p := programForCountingFS(t, fsys, root, root+"/entry.js")
	fsys.mu.Lock()
	clear(fsys.reads)
	clear(fsys.existsProbes)
	fsys.mu.Unlock()

	opts := PrepareOptions(Options{
		MainFields: []MainField{
			{Name: []string{"module"}, ForceRelative: true},
			{Name: []string{"main"}, ForceRelative: true},
		},
		Aliases:     []Alias{{Name: "@alias/dep", Targets: []string{"dep"}}},
		AliasFields: [][]string{{"browser"}},
		Fallbacks:   []Alias{{Name: "missing-pkg", Targets: []string{"./fallback-target.js"}}},
	})

	for i, importer := range importers {
		var tracker program.ExternalReadTracker
		tracked := p.WithExternalReadTracker(&tracker)

		for _, tc := range []struct {
			request, want string
		}{
			{"dep", depTarget},
			{"@alias/dep", depTarget},
			{"mapped-pkg", browserTarget},
			{"missing-pkg", fallbackTarget},
		} {
			got := opts.Resolve(tracked, tc.request, importer)
			if got.Error != "" || got.Path != tc.want {
				t.Fatalf("importer %d (%s) Resolve(%q) = %+v, want %q", i, importer, tc.request, got, tc.want)
			}
		}
		if !tracker.ObservedExternalFS() {
			t.Fatalf("importer %d (%s): expected ExternalReadTracker to observe external FS on cache hit/miss", i, importer)
		}
	}

	// Same-directory siblings with MainFields/Aliases/AliasFields/Fallbacks must
	// share cached resolutions rather than probing targets once per file.
	if probes := fsys.existsCount(browserTarget); probes != 1 {
		t.Fatalf("browserTarget FileExists probes across %d same-dir files = %d, want 1", siblings, probes)
	}
	if probes := fsys.existsCount(fallbackTarget); probes != 1 {
		t.Fatalf("fallbackTarget FileExists probes across %d same-dir files = %d, want 1", siblings, probes)
	}

	// An untracked cold resolution in a new directory must still mark a subsequent
	// tracked same-directory cache hit as having observed external FS.
	untrackedResult := opts.Resolve(p, "dep", root+"/other-dir/cold.js")
	if untrackedResult.Error != "" || untrackedResult.Path != depTarget {
		t.Fatalf("untracked cold Resolve = %+v, want %q", untrackedResult, depTarget)
	}
	var warmHitTracker program.ExternalReadTracker
	warmHitResult := opts.Resolve(p.WithExternalReadTracker(&warmHitTracker), "dep", root+"/other-dir/warm-sibling.js")
	if warmHitResult != untrackedResult || !warmHitTracker.ObservedExternalFS() {
		t.Fatalf("warm sibling hit = %+v, observedExternal=%v", warmHitResult, warmHitTracker.ObservedExternalFS())
	}

	// Cycle sentinel `__import__.js` retains its distinct recursive error message
	// without colliding with ordinary siblings or a directory named `__import__.js`.
	cycleOpts := PrepareOptions(Options{AliasFields: [][]string{{"browser"}}})
	for _, tc := range []struct {
		file, wantErr string
	}{
		{root + "/cycle/a.js", "Recursive alias while resolving 'y'"},
		{root + "/cycle/b.js", "Recursive alias while resolving 'y'"},
		{root + "/cycle/__import__.js", "Recursive alias while resolving 'x'"},
		{root + "/cycle/__import__.js/nested.js", "Recursive alias while resolving 'y'"},
	} {
		got := cycleOpts.Resolve(p, "x", tc.file)
		if got.Path != "" || got.Error != tc.wantErr {
			t.Fatalf("cycle Resolve(x from %s) = %+v, want error %q", tc.file, got, tc.wantErr)
		}
	}
}
