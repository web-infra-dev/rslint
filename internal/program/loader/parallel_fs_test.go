package loader

// cspell:ignore synctest

import (
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
)

type parallelProgramTestFS struct {
	vfs.FS
	directoryExists      func(tspath.RootedDirectoryPath) bool
	fileExists           func(tspath.RootedFilePath) bool
	getAccessibleEntries func(tspath.RootedDirectoryPath) vfs.Entries
	stat                 func(tspath.RootedPath) vfs.FileInfo
	readFile             func(tspath.RootedFilePath) (string, bool)
	realpath             func(tspath.RootedPath) tspath.RootedPath
	writeFile            func(tspath.RootedFilePath, string) error
	appendFile           func(tspath.RootedFilePath, string) error
	remove               func(tspath.RootedPath) error
	chtimes              func(tspath.RootedPath, time.Time, time.Time) error
}

func (f *parallelProgramTestFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	if f.directoryExists != nil {
		return f.directoryExists(path)
	}
	return f.FS.DirectoryExists(path)
}

func (f *parallelProgramTestFS) FileExists(path tspath.RootedFilePath) bool {
	if f.fileExists != nil {
		return f.fileExists(path)
	}
	return f.FS.FileExists(path)
}

func (f *parallelProgramTestFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	if f.getAccessibleEntries != nil {
		return f.getAccessibleEntries(path)
	}
	return f.FS.GetAccessibleEntries(path)
}

func (f *parallelProgramTestFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	if f.stat != nil {
		return f.stat(path)
	}
	return f.FS.Stat(path)
}

func (f *parallelProgramTestFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	if f.readFile != nil {
		return f.readFile(path)
	}
	return f.FS.ReadFile(path)
}

func (f *parallelProgramTestFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	if f.realpath != nil {
		return f.realpath(path)
	}
	return f.FS.Realpath(path)
}

func (f *parallelProgramTestFS) WriteFile(path tspath.RootedFilePath, content string) error {
	if f.writeFile != nil {
		return f.writeFile(path, content)
	}
	return f.FS.WriteFile(path, content)
}

func (f *parallelProgramTestFS) AppendFile(path tspath.RootedFilePath, content string) error {
	if f.appendFile != nil {
		return f.appendFile(path, content)
	}
	return f.FS.AppendFile(path, content)
}

func (f *parallelProgramTestFS) Remove(path tspath.RootedPath) error {
	if f.remove != nil {
		return f.remove(path)
	}
	return f.FS.Remove(path)
}

func (f *parallelProgramTestFS) Chtimes(path tspath.RootedPath, aTime time.Time, mTime time.Time) error {
	if f.chtimes != nil {
		return f.chtimes(path, aTime, mTime)
	}
	return f.FS.Chtimes(path, aTime, mTime)
}

type blockingRealpathQuery struct {
	calls       atomic.Int32
	release     chan struct{}
	releaseOnce sync.Once
}

func newBlockingRealpathQuery() *blockingRealpathQuery {
	return &blockingRealpathQuery{
		release: make(chan struct{}),
	}
}

func (q *blockingRealpathQuery) run(path tspath.RootedPath) tspath.RootedPath {
	q.calls.Add(1)
	<-q.release
	return path
}

func (q *blockingRealpathQuery) releaseAll() {
	q.releaseOnce.Do(func() { close(q.release) })
}

func TestParallelProgramFSCoalescesConcurrentRealpathMisses(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		gate := newBlockingRealpathQuery()
		defer gate.releaseAll()
		cached := newParallelProgramFS(&parallelProgramTestFS{realpath: gate.run})

		const workers = 32
		start := make(chan struct{})
		var ready sync.WaitGroup
		ready.Add(workers)
		results := make(chan tspath.RootedPath, workers)
		for range workers {
			go func() {
				ready.Done()
				<-start
				results <- cached.Realpath("/same/exact/path")
			}()
		}
		ready.Wait()
		close(start)

		// Wait until the owner is blocked in the underlying filesystem and all
		// other goroutines are blocked on its flight. This observes the same
		// state as a sleep, without depending on host scheduling speed.
		synctest.Wait()
		if got := gate.calls.Load(); got != 1 {
			t.Fatalf("underlying calls while cold query is blocked = %d, want 1", got)
		}
		gate.releaseAll()

		for range workers {
			if got := <-results; got != "/same/exact/path" {
				t.Fatalf("Realpath result = %q", got)
			}
		}
		if got := cached.Realpath("/same/exact/path"); got != "/same/exact/path" {
			t.Fatalf("warm Realpath result = %q", got)
		}
		if got := gate.calls.Load(); got != 1 {
			t.Fatalf("underlying calls after warm query = %d, want 1", got)
		}
	})
}

func TestParallelProgramFSDoesNotSerializeDifferentPaths(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		gate := newBlockingRealpathQuery()
		defer gate.releaseAll()
		cached := newParallelProgramFS(&parallelProgramTestFS{realpath: gate.run})
		results := make(chan tspath.RootedPath, 2)
		go func() { results <- cached.Realpath("/first") }()
		go func() { results <- cached.Realpath("/second") }()

		// Both goroutines must independently reach the underlying filesystem
		// before either query is released. synctest makes that observation
		// independent of runner load while retaining the concurrency assertion.
		synctest.Wait()
		if got := gate.calls.Load(); got != 2 {
			t.Fatalf("concurrent underlying calls for different paths = %d, want 2", got)
		}
		gate.releaseAll()

		seen := make(map[tspath.RootedPath]bool, 2)
		for range 2 {
			seen[<-results] = true
		}
		if !seen["/first"] || !seen["/second"] || len(seen) != 2 {
			t.Fatalf("Realpath results for different paths = %v", seen)
		}
	})
}

func TestParallelProgramFSPanicReleasesWaitersAndRetries(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		testParallelProgramFSPanicRemovesFailedFlight(t)
		testParallelProgramFSPanicReleasesWaiterAndRetries(t)
	})
}

func testParallelProgramFSPanicRemovesFailedFlight(t *testing.T) {
	const (
		path          = tspath.RootedPath("/panic-probe")
		injectedPanic = "injected filesystem panic"
	)

	cached := newParallelProgramFS(&parallelProgramTestFS{
		realpath: func(tspath.RootedPath) tspath.RootedPath { panic(injectedPanic) },
	})
	var ownerPanic any
	func() {
		defer func() { ownerPanic = recover() }()
		cached.Realpath(path)
	}()

	if ownerPanic != injectedPanic {
		t.Errorf("owner panic = %v, want %q", ownerPanic, injectedPanic)
	}
	if entry, loaded := cached.realpathCache.Load(path); loaded {
		t.Errorf("panicking owner retained failed cache entry %T", entry)
		cached.realpathCache.Delete(path)
	}
}

func testParallelProgramFSPanicReleasesWaiterAndRetries(t *testing.T) {
	const (
		path          = tspath.RootedPath("/panic-waiter")
		injectedPanic = "injected filesystem panic"
	)

	var calls atomic.Int32
	firstStarted := make(chan struct{})
	panicNow := make(chan struct{})
	ownerReleased := false
	defer func() {
		if !ownerReleased {
			close(panicNow)
		}
	}()
	base := &parallelProgramTestFS{
		realpath: func(path tspath.RootedPath) tspath.RootedPath {
			if calls.Add(1) == 1 {
				close(firstStarted)
				<-panicNow
				panic(injectedPanic)
			}
			return path
		},
	}
	cached := newParallelProgramFS(base)
	ownerPanic := make(chan any, 1)
	go func() {
		defer func() { ownerPanic <- recover() }()
		cached.Realpath(path)
	}()
	<-firstStarted

	entry, loaded := cached.realpathCache.Load(path)
	if !loaded {
		t.Fatal("owner flight is missing from the cache")
	}
	ownerFlight, ok := entry.(*realpathFlight)
	if !ok {
		t.Fatalf("owner cache entry = %T, want *realpathFlight", entry)
	}

	waiterResult := make(chan tspath.RootedPath, 1)
	go func() { waiterResult <- cached.Realpath(path) }()
	// Once the bubble is idle, an empty result, one underlying call, and the
	// original cache entry prove that the waiter is blocked on ownerFlight.
	synctest.Wait()

	waiterReturnedEarly := false
	var result tspath.RootedPath
	select {
	case result = <-waiterResult:
		waiterReturnedEarly = true
		t.Errorf("waiter returned before owner panic: %q", result)
	default:
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("underlying calls before owner panic = %d, want 1", got)
	}
	if actual, stillLoaded := cached.realpathCache.Load(path); !stillLoaded {
		t.Error("owner flight disappeared before owner panic")
	} else if actual != ownerFlight {
		t.Errorf("cache entry before owner panic = %T, want original owner flight", actual)
	}

	// The probe above verifies that production panic cleanup deletes a failed
	// flight. Delete this phase's flight first so this waiter isolates and tests
	// the cleanup's release-and-retry behavior without a broken delete making it spin forever.
	if !cached.realpathCache.CompareAndDelete(path, ownerFlight) {
		t.Error("failed to remove owner flight before panic")
		cached.realpathCache.Delete(path)
	}
	close(panicNow)
	ownerReleased = true
	if got := <-ownerPanic; got != injectedPanic {
		t.Errorf("owner panic = %v, want %q", got, injectedPanic)
	}

	if !waiterReturnedEarly {
		synctest.Wait()
		select {
		case result = <-waiterResult:
		default:
			t.Fatal("panic stranded a concurrent waiter")
		}
	}
	if result != path {
		t.Fatalf("retry after panic = %q", result)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("underlying calls after retry = %d, want 2", got)
	}
	cachedValue, loaded := cached.realpathCache.Load(path)
	if !loaded {
		t.Fatal("successful retry was not cached")
	}
	if value, ok := cachedValue.(tspath.RootedPath); !ok || value != path {
		t.Fatalf("cache entry after retry = %#v (%T), want tspath.RootedPath %q", cachedValue, cachedValue, path)
	}
	if cached.Realpath(path) != path || calls.Load() != 2 {
		t.Fatal("successful retry was not cached")
	}
}

func TestParallelProgramFSUsesExactCrossPlatformPathKeys(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	calls := make(map[tspath.RootedPath]int)
	cached := newParallelProgramFS(&parallelProgramTestFS{
		realpath: func(path tspath.RootedPath) tspath.RootedPath {
			mu.Lock()
			calls[path]++
			mu.Unlock()
			return path
		},
	})
	paths := []tspath.RootedPath{
		"/workspace/A.ts",
		"/workspace/a.ts",
		"/workspace/./a.ts",
		"C:/workspace/a.ts",
		`C:\workspace\a.ts`,
		"//server/share/a.ts",
		`\\server\share\a.ts`,
	}
	for _, path := range paths {
		if got := cached.Realpath(path); got != path {
			t.Fatalf("cold Realpath(%q) = %q", path, got)
		}
		if got := cached.Realpath(path); got != path {
			t.Fatalf("warm Realpath(%q) = %q", path, got)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for _, path := range paths {
		if got := calls[path]; got != 1 {
			t.Errorf("underlying calls for exact key %q = %d, want 1", path, got)
		}
	}
}

func TestParallelProgramFSCachesEmptyRealpath(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	cached := newParallelProgramFS(&parallelProgramTestFS{
		realpath: func(tspath.RootedPath) tspath.RootedPath {
			calls.Add(1)
			return ""
		},
	})
	if got := cached.Realpath("/missing"); got != "" {
		t.Fatalf("cold Realpath = %q, want empty", got)
	}
	if got := cached.Realpath("/missing"); got != "" {
		t.Fatalf("warm Realpath = %q, want empty", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("underlying calls = %d, want 1", got)
	}
}

func TestParallelProgramFSPreservesOtherVFSMethods(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	exists := false
	fileExistsCalls := 0
	readCalls := 0
	base := &parallelProgramTestFS{
		fileExists: func(tspath.RootedFilePath) bool {
			mu.Lock()
			defer mu.Unlock()
			fileExistsCalls++
			return exists
		},
		readFile: func(tspath.RootedFilePath) (string, bool) {
			mu.Lock()
			defer mu.Unlock()
			readCalls++
			return "content", true
		},
		writeFile: func(tspath.RootedFilePath, string) error {
			mu.Lock()
			exists = true
			mu.Unlock()
			return nil
		},
	}
	cached := newParallelProgramFS(base)

	if cached.FileExists("/mutable") {
		t.Fatal("initial FileExists returned true")
	}
	if err := cached.WriteFile("/mutable", "content"); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if !cached.FileExists("/mutable") {
		t.Fatal("FileExists was not delegated after WriteFile")
	}
	cached.ReadFile("/mutable")
	cached.ReadFile("/mutable")

	mu.Lock()
	defer mu.Unlock()
	if fileExistsCalls != 2 || readCalls != 2 {
		t.Fatalf("underlying calls: FileExists=%d ReadFile=%d", fileExistsCalls, readCalls)
	}
}

func TestParallelProgramFSCachesMetadataAndInvalidatesOnAllMutations(t *testing.T) {
	t.Parallel()

	var (
		mu            sync.Mutex
		exists        bool
		dirExists     bool
		entriesFiles  []string
		realpathValue tspath.RootedPath
		fileCalls     int
		dirCalls      int
		entriesCalls  int
		statCalls     int
		realpathCalls int
		readCalls     int
	)
	base := &parallelProgramTestFS{
		fileExists: func(tspath.RootedFilePath) bool {
			mu.Lock()
			defer mu.Unlock()
			fileCalls++
			return exists
		},
		directoryExists: func(tspath.RootedDirectoryPath) bool {
			mu.Lock()
			defer mu.Unlock()
			dirCalls++
			return dirExists
		},
		getAccessibleEntries: func(tspath.RootedDirectoryPath) vfs.Entries {
			mu.Lock()
			defer mu.Unlock()
			entriesCalls++
			return vfs.Entries{Files: append([]string(nil), entriesFiles...)}
		},
		stat: func(tspath.RootedPath) vfs.FileInfo {
			mu.Lock()
			defer mu.Unlock()
			statCalls++
			return nil
		},
		realpath: func(tspath.RootedPath) tspath.RootedPath {
			mu.Lock()
			defer mu.Unlock()
			realpathCalls++
			return realpathValue
		},
		readFile: func(tspath.RootedFilePath) (string, bool) {
			mu.Lock()
			defer mu.Unlock()
			readCalls++
			return "text", exists
		},
		writeFile: func(tspath.RootedFilePath, string) error {
			mu.Lock()
			exists = true
			dirExists = true
			entriesFiles = []string{"a.ts"}
			realpathValue = "/real/v1"
			mu.Unlock()
			return nil
		},
		appendFile: func(tspath.RootedFilePath, string) error {
			mu.Lock()
			entriesFiles = []string{"a.ts", "b.ts"}
			realpathValue = "/real/v2"
			mu.Unlock()
			return nil
		},
		chtimes: func(tspath.RootedPath, time.Time, time.Time) error {
			mu.Lock()
			realpathValue = "/real/v3"
			mu.Unlock()
			return nil
		},
		remove: func(tspath.RootedPath) error {
			mu.Lock()
			exists = false
			dirExists = false
			entriesFiles = nil
			realpathValue = ""
			mu.Unlock()
			return nil
		},
	}
	cached := newParallelProgramFS(base)

	probeAll := func() (bool, bool, []string, vfs.FileInfo, tspath.RootedPath) {
		return cached.FileExists("/dir/a.ts"),
			cached.DirectoryExists("/dir"),
			cached.GetAccessibleEntries("/dir").Files,
			cached.Stat("/dir/a.ts"),
			cached.Realpath("/dir/a.ts")
	}

	// Cold + warm before mutations: 1 underlying call per metadata op, ReadFile uncached.
	_, _, _, _, _ = probeAll()
	gotFile, gotDir, gotEntries, _, gotReal := probeAll()
	if gotFile || gotDir || len(gotEntries) != 0 || gotReal != "" {
		t.Fatalf("unexpected initial state: file=%v dir=%v entries=%v real=%q", gotFile, gotDir, gotEntries, gotReal)
	}
	_, _ = cached.ReadFile("/dir/a.ts")
	_, _ = cached.ReadFile("/dir/a.ts")
	mu.Lock()
	if fileCalls != 1 || dirCalls != 1 || entriesCalls != 1 || statCalls != 1 || realpathCalls != 1 || readCalls != 2 {
		mu.Unlock()
		t.Fatalf("unexpected initial call counts: file=%d dir=%d entries=%d stat=%d real=%d read=%d",
			fileCalls, dirCalls, entriesCalls, statCalls, realpathCalls, readCalls)
	}
	mu.Unlock()

	if err := cached.WriteFile("/dir/a.ts", "x"); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	gotFile, gotDir, gotEntries, _, gotReal = probeAll()
	if !gotFile || !gotDir || len(gotEntries) != 1 || gotReal != "/real/v1" {
		t.Fatalf("after WriteFile: file=%v dir=%v entries=%v real=%q", gotFile, gotDir, gotEntries, gotReal)
	}

	if err := cached.AppendFile("/dir/a.ts", "y"); err != nil {
		t.Fatalf("AppendFile: %v", err)
	}
	_, _, gotEntries, _, gotReal = probeAll()
	if len(gotEntries) != 2 || gotReal != "/real/v2" {
		t.Fatalf("after AppendFile: entries=%v real=%q", gotEntries, gotReal)
	}

	now := time.Now()
	if err := cached.Chtimes("/dir/a.ts", now, now); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	_, _, _, _, gotReal = probeAll()
	if gotReal != "/real/v3" {
		t.Fatalf("after Chtimes: real=%q, want /real/v3", gotReal)
	}

	if err := cached.Remove("/dir/a.ts"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	gotFile, gotDir, gotEntries, _, gotReal = probeAll()
	if gotFile || gotDir || len(gotEntries) != 0 || gotReal != "" {
		t.Fatalf("after Remove: file=%v dir=%v entries=%v real=%q", gotFile, gotDir, gotEntries, gotReal)
	}

	mu.Lock()
	defer mu.Unlock()
	if fileCalls != 5 || dirCalls != 5 || entriesCalls != 5 || statCalls != 5 || realpathCalls != 5 {
		t.Fatalf("mutation invalidation counts mismatch: file=%d dir=%d entries=%d stat=%d real=%d (want 5 each)",
			fileCalls, dirCalls, entriesCalls, statCalls, realpathCalls)
	}
}

func BenchmarkParallelProgramFSCachedQueries(b *testing.B) {
	dir := tspath.NormalizePath(b.TempDir())
	filePath := tspath.ResolvePath(dir, "src/index.ts")
	writeProgramBuildFixture(b, dir, map[string]string{
		"src/index.ts": "export const value = 1;\n",
	})
	srcDir := tspath.ResolvePath(dir, "src")
	spaces := rslintconfig.NewPathSpaceSnapshot(nil, nil,
		rslintconfig.DirectoryIdentity{LexicalPath: dir, CanonicalPath: dir},
		rslintconfig.DirectoryIdentity{LexicalPath: srcDir, CanonicalPath: srcDir},
	)
	files := []target.File{
		{PathIdentity: rslintconfig.PathIdentity{
			Path:                filePath,
			CanonicalPath:       filePath,
			CanonicalParentPath: srcDir,
		}},
	}
	baseDisk := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	frozen, err := WithFrozenIO(&frozenCaseFlagFS{FS: baseDisk, caseSensitive: false}, spaces, files)
	if err != nil {
		b.Fatal(err)
	}
	metadata := newProgramMetadataFS(frozen)
	parallel := newParallelProgramFS(metadata)

	rootedFile := tspath.RootedFilePathFromAbsolute(filePath)
	rootedDir := tspath.RootedDirectoryPathFromAbsolute(srcDir)
	rootedPath := tspath.RootedPathFromAbsolute(filePath)

	if !parallel.FileExists(rootedFile) {
		b.Fatal("expected FileExists true")
	}
	if !parallel.DirectoryExists(rootedDir) {
		b.Fatal("expected DirectoryExists true")
	}
	if entries := parallel.GetAccessibleEntries(rootedDir); len(entries.Files) == 0 {
		b.Fatal("expected GetAccessibleEntries files")
	}
	if info := parallel.Stat(rootedPath); info == nil {
		b.Fatal("expected Stat info")
	}
	if rp := parallel.Realpath(rootedPath); rp == "" {
		b.Fatal("expected Realpath")
	}

	b.Run("FileExists", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if !parallel.FileExists(rootedFile) {
				b.Fatal("unexpected FileExists false")
			}
		}
	})
	b.Run("DirectoryExists", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if !parallel.DirectoryExists(rootedDir) {
				b.Fatal("unexpected DirectoryExists false")
			}
		}
	})
	b.Run("GetAccessibleEntries", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if entries := parallel.GetAccessibleEntries(rootedDir); len(entries.Files) == 0 {
				b.Fatal("unexpected empty entries")
			}
		}
	})
	b.Run("Stat", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if info := parallel.Stat(rootedPath); info == nil {
				b.Fatal("unexpected nil Stat")
			}
		}
	})
	b.Run("parallel-mixed", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				_ = parallel.FileExists(rootedFile)
				_ = parallel.DirectoryExists(rootedDir)
				_ = parallel.GetAccessibleEntries(rootedDir)
				_ = parallel.Stat(rootedPath)
				_ = parallel.Realpath(rootedPath)
			}
		})
	})
}
