package loader

// cspell:ignore synctest

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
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
	"github.com/web-infra-dev/rslint/internal/utils"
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
	realpathCache := &cached.currentGeneration().realpathCache
	if entry, loaded := realpathCache.Load(path); loaded {
		t.Errorf("panicking owner retained failed cache entry %T", entry)
		realpathCache.Delete(path)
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

	realpathCache := &cached.currentGeneration().realpathCache
	entry, loaded := realpathCache.Load(path)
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
	if actual, stillLoaded := realpathCache.Load(path); !stillLoaded {
		t.Error("owner flight disappeared before owner panic")
	} else if actual != ownerFlight {
		t.Errorf("cache entry before owner panic = %T, want original owner flight", actual)
	}

	// The probe above verifies that production panic cleanup deletes a failed
	// flight. Delete this phase's flight first so this waiter isolates and tests
	// the cleanup's release-and-retry behavior without a broken delete making it spin forever.
	if !realpathCache.CompareAndDelete(path, ownerFlight) {
		t.Error("failed to remove owner flight before panic")
		realpathCache.Delete(path)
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
	cachedValue, loaded := realpathCache.Load(path)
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
	// Chtimes rotates only Stat metadata, preserving existence, directory
	// entries, and resolved paths from the current generation.
	_, _, gotEntries, _, gotReal = probeAll()
	if len(gotEntries) != 2 || gotReal != "/real/v2" {
		t.Fatalf("after Chtimes: entries=%v real=%q, want [a.ts b.ts] and /real/v2", gotEntries, gotReal)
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
	if fileCalls != 4 || dirCalls != 4 || entriesCalls != 4 || realpathCalls != 4 || statCalls != 5 {
		t.Fatalf("mutation invalidation counts mismatch: file=%d dir=%d entries=%d real=%d (want 4 each), stat=%d (want 5)",
			fileCalls, dirCalls, entriesCalls, realpathCalls, statCalls)
	}
}

func TestParallelProgramFSLateLookupsDoNotOverwritePostMutationGeneration(t *testing.T) {
	t.Parallel()

	t.Run("disk-backed FileExists across WriteFile", func(t *testing.T) {
		t.Parallel()

		path := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(tspath.NormalizePath(t.TempDir()), "generated.ts"))
		var queried atomic.Bool
		observed := make(chan struct{})
		resume := make(chan struct{})
		disk := &parallelProgramTestFS{
			FS: osvfs.FS(),
			fileExists: func(p tspath.RootedFilePath) bool {
				exists := osvfs.FS().FileExists(p)
				if queried.CompareAndSwap(false, true) {
					close(observed)
					<-resume
				}
				return exists
			},
		}
		programFS := newParallelProgramFS(disk)
		old := make(chan bool, 1)
		go func() { old <- programFS.FileExists(path) }()
		<-observed

		if err := programFS.WriteFile(path, "export const item = 1;\n"); err != nil {
			close(resume)
			t.Fatal(err)
		}
		afterWrite := programFS.FileExists(path)
		close(resume)
		if <-old || !afterWrite {
			t.Fatalf("invalid setup, FileExists immediately after write = %t", afterWrite)
		}
		if !programFS.FileExists(path) {
			t.Fatal("FileExists regressed from true to false after older lookup completed")
		}
	})

	t.Run("all cached operations publish only into their captured generation", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			var (
				mu           sync.Mutex
				present      bool
				fileFirst    atomic.Bool
				dirFirst     atomic.Bool
				entriesFirst atomic.Bool
				statFirst    atomic.Bool
				realFirst    atomic.Bool
				observed     sync.WaitGroup
				resume       = make(chan struct{})
			)
			observed.Add(5)
			pauseOnce := func(flag *atomic.Bool) {
				if flag.CompareAndSwap(false, true) {
					observed.Done()
					<-resume
				}
			}
			isPresent := func() bool {
				mu.Lock()
				defer mu.Unlock()
				return present
			}
			base := &parallelProgramTestFS{
				fileExists: func(tspath.RootedFilePath) bool {
					v := isPresent()
					pauseOnce(&fileFirst)
					return v
				},
				directoryExists: func(tspath.RootedDirectoryPath) bool {
					v := isPresent()
					pauseOnce(&dirFirst)
					return v
				},
				getAccessibleEntries: func(tspath.RootedDirectoryPath) vfs.Entries {
					v := isPresent()
					pauseOnce(&entriesFirst)
					if v {
						return vfs.Entries{Files: []string{"generated.ts"}}
					}
					return vfs.Entries{}
				},
				stat: func(tspath.RootedPath) vfs.FileInfo {
					v := isPresent()
					pauseOnce(&statFirst)
					if v {
						return osvfs.FS().Stat(tspath.RootedPathFromAbsolute("/"))
					}
					return nil
				},
				realpath: func(tspath.RootedPath) tspath.RootedPath {
					v := isPresent()
					pauseOnce(&realFirst)
					if v {
						return "/dir/generated.ts"
					}
					return ""
				},
				writeFile: func(tspath.RootedFilePath, string) error {
					mu.Lock()
					present = true
					mu.Unlock()
					return nil
				},
			}
			programFS := newParallelProgramFS(base)
			var oldDone sync.WaitGroup
			oldDone.Add(5)
			go func() { defer oldDone.Done(); _ = programFS.FileExists("/dir/generated.ts") }()
			go func() { defer oldDone.Done(); _ = programFS.DirectoryExists("/dir") }()
			go func() { defer oldDone.Done(); _ = programFS.GetAccessibleEntries("/dir") }()
			go func() { defer oldDone.Done(); _ = programFS.Stat("/dir/generated.ts") }()
			go func() { defer oldDone.Done(); _ = programFS.Realpath("/dir/generated.ts") }()
			observed.Wait()

			if err := programFS.WriteFile("/dir/generated.ts", "export {};\n"); err != nil {
				close(resume)
				t.Fatal(err)
			}
			if !programFS.FileExists("/dir/generated.ts") ||
				!programFS.DirectoryExists("/dir") ||
				len(programFS.GetAccessibleEntries("/dir").Files) != 1 ||
				programFS.Stat("/dir/generated.ts") == nil ||
				programFS.Realpath("/dir/generated.ts") != "/dir/generated.ts" {
				close(resume)
				t.Fatal("post-write generation did not observe written state")
			}

			close(resume)
			oldDone.Wait()

			if !programFS.FileExists("/dir/generated.ts") {
				t.Error("late pre-write FileExists overwrote post-write generation")
			}
			if !programFS.DirectoryExists("/dir") {
				t.Error("late pre-write DirectoryExists overwrote post-write generation")
			}
			if got := programFS.GetAccessibleEntries("/dir").Files; len(got) != 1 {
				t.Errorf("late pre-write GetAccessibleEntries overwrote post-write generation: %v", got)
			}
			if programFS.Stat("/dir/generated.ts") == nil {
				t.Error("late pre-write Stat overwrote post-write generation")
			}
			if got := programFS.Realpath("/dir/generated.ts"); got != "/dir/generated.ts" {
				t.Errorf("late pre-write Realpath overwrote post-write generation: %q", got)
			}
		})
	})

	t.Run("late pre-Chtimes Stat does not overwrite post-Chtimes Stat token", func(t *testing.T) {
		t.Parallel()

		root := tspath.NormalizePath(t.TempDir())
		realFile := tspath.ResolvePath(root, "real-marker")
		if err := os.WriteFile(filepath.FromSlash(realFile), []byte("marker"), 0o600); err != nil {
			t.Fatal(err)
		}
		markerStat := osvfs.FS().Stat(tspath.RootedPathFromAbsolute(realFile))
		if markerStat == nil {
			t.Fatal("expected real marker metadata")
		}
		_ = os.SameFile(markerStat, markerStat)
		marker := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "marker"))

		synctest.Test(t, func(t *testing.T) {
			var (
				mu        sync.Mutex
				present   bool
				statFirst atomic.Bool
				observed  = make(chan struct{})
				resume    = make(chan struct{})
			)
			base := &parallelProgramTestFS{
				FS: osvfs.FS(),
				stat: func(tspath.RootedPath) vfs.FileInfo {
					mu.Lock()
					v := present
					mu.Unlock()
					if statFirst.CompareAndSwap(false, true) {
						close(observed)
						<-resume
					}
					if v {
						return markerStat
					}
					return nil
				},
				chtimes: func(tspath.RootedPath, time.Time, time.Time) error {
					mu.Lock()
					present = true
					mu.Unlock()
					return nil
				},
				realpath: func(path tspath.RootedPath) tspath.RootedPath {
					return path
				},
			}
			programFS := newParallelProgramFS(base)
			old := make(chan vfs.FileInfo, 1)
			go func() { old <- programFS.Stat(marker) }()
			<-observed

			now := time.Now()
			if err := programFS.Chtimes(marker, now, now); err != nil {
				close(resume)
				t.Fatal(err)
			}
			afterTouch := programFS.Stat(marker)
			close(resume)
			if <-old != nil || afterTouch == nil {
				t.Fatalf("invalid setup: afterTouch=%v", afterTouch)
			}
			if got := programFS.Stat(marker); got == nil {
				t.Fatal("late pre-Chtimes Stat overwrote post-Chtimes Stat entry")
			}
		})
	})
}

func TestParallelProgramFSChtimesRefreshesAliasesAndPreservesUnrelatedMetadata(t *testing.T) {
	previous := runtime.GOMAXPROCS(max(2, runtime.GOMAXPROCS(0)))
	t.Cleanup(func() {
		runtime.GOMAXPROCS(previous)
	})

	for _, kind := range []string{"same-name", "frozen-target", "symlink", "hard-link"} {
		t.Run(kind, func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			writeProgramBuildFixture(t, root, map[string]string{
				"a.json":       `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
				"b.json":       `{"compilerOptions":{"noLib":true},"files":["b.ts"]}`,
				"a.ts":         `import "./dep"; import "./untouched"; import "./linked/sub";`,
				"b.ts":         "export const b = 0;\n",
				"dep.ts":       "export const dep = 1;\n",
				"untouched.ts": "export const untouched = 1;\n",
				"v1/sub.ts":    "export const sub = 1;\n",
				"v2/sub.ts":    "export const sub = 2;\n",
			})
			linkedDir := filepath.FromSlash(tspath.ResolvePath(root, "linked"))
			v1Dir := filepath.FromSlash(tspath.ResolvePath(root, "v1"))
			v2Dir := filepath.FromSlash(tspath.ResolvePath(root, "v2"))
			haveDirSymlink := os.Symlink(v1Dir, linkedDir) == nil

			physical := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "dep.ts"))
			alias := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "alias.ts"))
			untouched := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "untouched.ts"))
			linkedSub := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "linked/sub.ts"))

			backing := bundled.WrapFS(osvfs.FS())
			var err error
			switch kind {
			case "same-name":
				alias = physical
			case "frozen-target":
				backing, err = WithFrozenIO(backing, nil, []target.File{{
					PathIdentity: rslintconfig.PathIdentity{
						Path:                alias.AsString(),
						CanonicalPath:       physical.AsString(),
						CanonicalParentPath: root,
					},
				}})
				if err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink(filepath.FromSlash(physical.AsString()), filepath.FromSlash(alias.AsString())); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			case "hard-link":
				if err := os.Link(filepath.FromSlash(physical.AsString()), filepath.FromSlash(alias.AsString())); err != nil {
					t.Skipf("hard link unavailable: %v", err)
				}
			}

			initial := time.Unix(1700000000, 0)
			updated := initial.Add(2 * time.Hour)
			if err := backing.Chtimes(physical, initial, initial); err != nil {
				t.Fatal(err)
			}

			session := NewSession(backing)
			set, err := session.BuildProjects(ProjectBuildRequest{
				Configs: map[string]rslintconfig.RslintConfig{root: projectConfig("a.json", "b.json")},
				Scope:   AllDeclared,
			})
			if err != nil || set.Len() != 2 {
				t.Fatalf("BuildProjects returned %d Programs, err %v", set.Len(), err)
			}
			published := set.Programs()[0]
			programFS := published.FS()

			modTime := func(fs vfs.FS, path tspath.RootedPath) time.Time {
				t.Helper()
				info := fs.Stat(path)
				if info == nil {
					t.Fatalf("Stat returned nil for %s", path)
				}
				return info.ModTime()
			}

			for _, path := range []tspath.RootedPath{physical, alias} {
				if got := modTime(programFS, path); !got.Equal(initial) {
					t.Fatalf("initial mtime for %s = %s, want %s", path, got, initial)
				}
			}
			if !programFS.FileExists(untouched) || programFS.Stat(untouched.AsPath()) == nil {
				t.Fatal("expected untouched.ts to be cached in published Program FS")
			}
			var wantV1Sub tspath.RootedPath
			if haveDirSymlink {
				wantV1Sub = programFS.Realpath(linkedSub)
				_ = os.Remove(linkedDir)
				if err := os.Symlink(v2Dir, linkedDir); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Remove(filepath.FromSlash(untouched.AsString())); err != nil {
				t.Fatal(err)
			}

			if err := session.FS().Chtimes(alias, updated, updated); err != nil {
				t.Fatal(err)
			}
			for _, path := range []tspath.RootedPath{alias, physical} {
				if got := modTime(programFS, path); !got.Equal(updated) {
					t.Fatalf("mtime for %s after Chtimes = %s, want %s", path, got, updated)
				}
			}
			if gotExists, gotStat := programFS.FileExists(untouched), programFS.Stat(untouched.AsPath()) != nil; gotExists != gotStat || !gotExists {
				t.Fatalf("unrelated untouched.ts metadata split after Chtimes: FileExists=%t Stat=%t", gotExists, gotStat)
			}
			if haveDirSymlink {
				if got := programFS.Realpath(linkedSub); got != wantV1Sub {
					t.Fatalf("published Realpath changed after Chtimes: got %s, want %s", got, wantV1Sub)
				}
			}
		})
	}
}

func TestParallelProgramFSChtimesDoesNotRetainUnreadStatEntries(t *testing.T) {
	t.Parallel()

	const pathCount = 128
	for _, exists := range []bool{true, false} {
		t.Run(fmt.Sprintf("exists=%t", exists), func(t *testing.T) {
			t.Parallel()

			root := tspath.NormalizePath(t.TempDir())
			session := NewSession(bundled.WrapFS(osvfs.FS()))
			session.context.enableConcurrentProgramQueries()
			programFS := session.context.compilerFS().(*parallelProgramFS)
			now := time.Now()
			for i := range pathCount {
				path := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, fmt.Sprintf("marker-%d", i)))
				if exists {
					if err := os.WriteFile(filepath.FromSlash(path.AsString()), nil, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				err := session.FS().Chtimes(path, now, now)
				if (exists && err != nil) || (!exists && !os.IsNotExist(err)) {
					t.Fatalf("unexpected Chtimes result for %s: %v", path, err)
				}
			}
			retained := 0
			programFS.currentGeneration().statCache.Range(func(_, _ any) bool {
				retained++
				return true
			})
			if retained != 0 {
				t.Fatalf("%d Chtimes calls without Stat queries retained %d statCache entries, want 0", pathCount, retained)
			}
		})
	}
}

func TestParallelProgramFSConcurrentAliasStatAndChtimes(t *testing.T) {
	t.Parallel()

	t.Run("paused Stat on alias does not publish stale timestamp after Chtimes on physical", func(t *testing.T) {
		t.Parallel()

		root := tspath.NormalizePath(t.TempDir())
		physical := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "dep.ts"))
		alias := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "alias.ts"))
		if err := os.WriteFile(filepath.FromSlash(physical.AsString()), []byte("export const x = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(filepath.FromSlash(physical.AsString()), filepath.FromSlash(alias.AsString())); err != nil {
			t.Skipf("hard link unavailable: %v", err)
		}
		initial := time.Unix(1700000000, 0)
		updated := initial.Add(3 * time.Hour)
		if err := osvfs.FS().Chtimes(physical, initial, initial); err != nil {
			t.Fatal(err)
		}

		var pausedOnce atomic.Bool
		observed := make(chan struct{})
		resume := make(chan struct{})
		base := &parallelProgramTestFS{
			FS: bundled.WrapFS(osvfs.FS()),
			stat: func(path tspath.RootedPath) vfs.FileInfo {
				info := osvfs.FS().Stat(path)
				if path == alias && pausedOnce.CompareAndSwap(false, true) {
					close(observed)
					<-resume
				}
				return info
			},
		}
		session := NewSession(base)
		session.context.enableConcurrentProgramQueries()
		programFS := session.context.compilerFS()

		oldInfo := make(chan vfs.FileInfo, 1)
		go func() {
			oldInfo <- programFS.Stat(alias)
		}()
		<-observed

		if err := session.FS().Chtimes(physical, updated, updated); err != nil {
			close(resume)
			t.Fatal(err)
		}
		fresh := programFS.Stat(alias)
		close(resume)
		stale := <-oldInfo
		if stale == nil || !stale.ModTime().Equal(initial) {
			t.Fatalf("expected paused Stat(alias) to observe initial mtime, got %v", stale)
		}
		if fresh == nil || !fresh.ModTime().Equal(updated) {
			t.Fatalf("expected post-Chtimes Stat(alias) to observe updated mtime, got %v", fresh)
		}
		if after := programFS.Stat(alias); after == nil || !after.ModTime().Equal(updated) {
			t.Fatalf("stale pre-Chtimes Stat(alias) overwrote updated mtime: got %v, want %s", after, updated)
		}
	})

	t.Run("concurrent Stat and Chtimes across hard-link and symlink aliases converge on final timestamp", func(t *testing.T) {
		t.Parallel()

		root := tspath.NormalizePath(t.TempDir())
		physical := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "dep.ts"))
		hardAlias := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "hard.ts"))
		symAlias := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "sym.ts"))
		if err := os.WriteFile(filepath.FromSlash(physical.AsString()), []byte("export const x = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(filepath.FromSlash(physical.AsString()), filepath.FromSlash(hardAlias.AsString())); err != nil {
			t.Skipf("hard link unavailable: %v", err)
		}
		haveSymlink := os.Symlink(filepath.FromSlash(physical.AsString()), filepath.FromSlash(symAlias.AsString())) == nil

		session := NewSession(bundled.WrapFS(osvfs.FS()))
		session.context.enableConcurrentProgramQueries()
		programFS := session.context.compilerFS()

		aliases := []tspath.RootedPath{physical, hardAlias}
		if haveSymlink {
			aliases = append(aliases, symAlias)
		}

		stopReaders := make(chan struct{})
		var readers sync.WaitGroup
		for _, p := range aliases {
			readers.Go(func() {
				for {
					select {
					case <-stopReaders:
						return
					default:
						_ = programFS.Stat(p)
					}
				}
			})
		}

		baseTime := time.Unix(1700000000, 0)
		var finalTime time.Time
		for step := range 40 {
			finalTime = baseTime.Add(time.Duration(step+1) * time.Minute)
			target := aliases[step%len(aliases)]
			if step%2 == 0 {
				if err := session.FS().Chtimes(target, finalTime, finalTime); err != nil {
					close(stopReaders)
					readers.Wait()
					t.Fatal(err)
				}
			} else {
				if err := programFS.Chtimes(target, finalTime, finalTime); err != nil {
					close(stopReaders)
					readers.Wait()
					t.Fatal(err)
				}
			}
		}
		close(stopReaders)
		readers.Wait()

		for _, p := range aliases {
			info := programFS.Stat(p)
			if info == nil || !info.ModTime().Equal(finalTime) {
				t.Fatalf("Stat(%s) after concurrent Chtimes = %v, want %s", p, info, finalTime)
			}
		}
	})
}

type taggedStatFileInfo struct {
	fs.FileInfo
	tags []string
}

type decoratedStatFileInfo struct {
	fs.FileInfo
}

type syntheticComparableFileInfo struct {
	name    string
	size    int64
	mode    fs.FileMode
	modTime time.Time
}

func (i syntheticComparableFileInfo) Name() string       { return i.name }
func (i syntheticComparableFileInfo) Size() int64        { return i.size }
func (i syntheticComparableFileInfo) Mode() fs.FileMode  { return i.mode }
func (i syntheticComparableFileInfo) ModTime() time.Time { return i.modTime }
func (i syntheticComparableFileInfo) IsDir() bool        { return i.mode.IsDir() }
func (i syntheticComparableFileInfo) Sys() any           { return nil }

func openParallelSessionProgramFS(t *testing.T, root string, backing vfs.FS) (*Session, vfs.FS) {
	t.Helper()
	writeProgramBuildFixture(t, root, map[string]string{
		"a.json": `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
		"b.json": `{"compilerOptions":{"noLib":true},"files":["b.ts"]}`,
		"a.ts":   "export const a = 1;\n",
		"b.ts":   "export const b = 2;\n",
	})
	session := NewSession(backing)
	set, err := session.BuildProjects(ProjectBuildRequest{
		Configs: map[string]rslintconfig.RslintConfig{root: projectConfig("a.json", "b.json")},
		Scope:   AllDeclared,
	})
	if err != nil || set.Len() != 2 {
		t.Fatalf("BuildProjects returned %d Programs, err %v", set.Len(), err)
	}
	return session, set.Programs()[0].FS()
}

func TestParallelProgramFSStatIdentityAndWrapperIsolation(t *testing.T) {
	previous := runtime.GOMAXPROCS(max(2, runtime.GOMAXPROCS(0)))
	t.Cleanup(func() {
		runtime.GOMAXPROCS(previous)
	})

	t.Run("non-comparable FileInfo does not panic on Chtimes", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		writeProgramBuildFixture(t, root, map[string]string{"marker": "", "other.ts": "export {};\n"})
		base := bundled.WrapFS(osvfs.FS())
		backing := &parallelProgramTestFS{
			FS: base,
			stat: func(path tspath.RootedPath) vfs.FileInfo {
				info := base.Stat(path)
				if info == nil {
					return nil
				}
				return taggedStatFileInfo{FileInfo: info, tags: []string{"disk"}}
			},
		}
		session, programFS := openParallelSessionProgramFS(t, root, backing)
		other := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "other.ts"))
		marker := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "marker"))
		if programFS.Stat(other) == nil {
			t.Fatal("expected cached Stat for other.ts")
		}
		updated := time.Unix(1700007200, 0)
		if err := session.FS().Chtimes(marker, updated, updated); err != nil {
			t.Fatalf("Chtimes failed: %v", err)
		}
		if got := base.Stat(marker); got == nil || !got.ModTime().Equal(updated) {
			t.Fatalf("marker timestamp was not updated: %v", got)
		}
	})

	t.Run("equal comparable FileInfo values on distinct files stay isolated", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		writeProgramBuildFixture(t, root, map[string]string{"left/index.ts": "same", "right/index.ts": "same"})
		left := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "left/index.ts"))
		right := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "right/index.ts"))
		initial := time.Unix(1700000000, 0)
		base := bundled.WrapFS(osvfs.FS())
		for _, p := range []tspath.RootedPath{left, right} {
			if err := base.Chtimes(p, initial, initial); err != nil {
				t.Fatal(err)
			}
		}
		backing := &parallelProgramTestFS{
			FS: base,
			stat: func(path tspath.RootedPath) vfs.FileInfo {
				info := base.Stat(path)
				if info == nil {
					return nil
				}
				return syntheticComparableFileInfo{
					name:    info.Name(),
					size:    info.Size(),
					mode:    info.Mode(),
					modTime: info.ModTime(),
				}
			},
		}
		session, programFS := openParallelSessionProgramFS(t, root, backing)
		leftFile := tspath.RootedFilePathFromPath(left)
		if !programFS.FileExists(leftFile) || programFS.Stat(left) == nil {
			t.Fatal("expected left/index.ts to be cached")
		}
		if err := base.Remove(left); err != nil {
			t.Fatal(err)
		}
		updated := initial.Add(2 * time.Hour)
		if err := session.FS().Chtimes(right, updated, updated); err != nil {
			t.Fatal(err)
		}
		if gotExists, gotStat := programFS.FileExists(leftFile), programFS.Stat(left) != nil; !gotExists || !gotStat {
			t.Fatalf("touching right/index.ts evicted left/index.ts: FileExists=%t Stat=%t", gotExists, gotStat)
		}
	})

	for _, kind := range []string{"symlink", "frozen-target"} {
		t.Run("decorated OS FileInfo/"+kind, func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			writeProgramBuildFixture(t, root, map[string]string{"dep.ts": "export {};\n"})
			physical := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "dep.ts"))
			alias := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "alias.ts"))
			base := bundled.WrapFS(osvfs.FS())
			if kind == "symlink" {
				if err := os.Symlink(filepath.FromSlash(physical.AsString()), filepath.FromSlash(alias.AsString())); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			} else {
				var err error
				base, err = WithFrozenIO(base, nil, []target.File{{
					PathIdentity: rslintconfig.PathIdentity{
						Path:                alias.AsString(),
						CanonicalPath:       physical.AsString(),
						CanonicalParentPath: root,
					},
				}})
				if err != nil {
					t.Fatal(err)
				}
			}
			initial := time.Unix(1700000000, 0)
			updated := initial.Add(2 * time.Hour)
			if err := base.Chtimes(physical, initial, initial); err != nil {
				t.Fatal(err)
			}
			backing := &parallelProgramTestFS{
				FS: base,
				stat: func(path tspath.RootedPath) vfs.FileInfo {
					info := base.Stat(path)
					if info == nil {
						return nil
					}
					return &decoratedStatFileInfo{FileInfo: info}
				},
			}
			session, programFS := openParallelSessionProgramFS(t, root, backing)
			for _, p := range []tspath.RootedPath{alias, physical} {
				if info := programFS.Stat(p); info == nil || !info.ModTime().Equal(initial) {
					t.Fatalf("initial Stat(%s) = %v, want %s", p, info, initial)
				}
			}
			if err := session.FS().Chtimes(alias, updated, updated); err != nil {
				t.Fatal(err)
			}
			for _, p := range []tspath.RootedPath{alias, physical} {
				if info := programFS.Stat(p); info == nil || !info.ModTime().Equal(updated) {
					t.Fatalf("post-Chtimes Stat(%s) = %v, want %s", p, info, updated)
				}
			}
		})
	}

	t.Run("unrelated pending Stat publishes despite concurrent Chtimes", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		probe := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "probe.bin"))
		marker := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "marker"))
		base := bundled.WrapFS(osvfs.FS())
		var armed atomic.Bool
		observed := make(chan struct{})
		resume := make(chan struct{})
		release := sync.OnceFunc(func() { close(resume) })
		defer release()

		backing := &parallelProgramTestFS{
			FS: base,
			stat: func(path tspath.RootedPath) vfs.FileInfo {
				info := base.Stat(path)
				if path == probe && armed.CompareAndSwap(true, false) {
					close(observed)
					<-resume
				}
				return info
			},
		}
		session, programFS := openParallelSessionProgramFS(t, root, backing)
		writeProgramBuildFixture(t, root, map[string]string{"probe.bin": "probe", "marker": ""})
		probeFile := tspath.RootedFilePathFromPath(probe)
		if !programFS.FileExists(probeFile) {
			t.Fatal("expected probe.bin to exist")
		}

		armed.Store(true)
		done := make(chan vfs.FileInfo, 1)
		go func() { done <- programFS.Stat(probe) }()
		<-observed

		now := time.Now()
		if err := session.FS().Chtimes(marker, now, now); err != nil {
			t.Fatal(err)
		}
		release()
		if <-done == nil {
			t.Fatal("expected non-nil Stat for probe.bin")
		}
		if err := base.Remove(probe); err != nil {
			t.Fatal(err)
		}
		if gotExists, gotStat := programFS.FileExists(probeFile), programFS.Stat(probe) != nil; gotExists != gotStat || !gotStat {
			t.Fatalf("Chtimes on marker discarded unrelated pending Stat(probe.bin): FileExists=%t Stat=%t", gotExists, gotStat)
		}
	})

	t.Run("cached OverlayVFS entries incur zero Realpath calls during Chtimes", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		writeProgramBuildFixture(t, root, map[string]string{"marker": ""})
		const virtualCount = 128
		virtual := make(map[string]string, virtualCount)
		for i := range virtualCount {
			virtual[tspath.ResolvePath(root, fmt.Sprintf("virtual/%03d.ts", i))] = "export {};\n"
		}
		var realpathCalls atomic.Int64
		base := bundled.WrapFS(osvfs.FS())
		counting := &parallelProgramTestFS{
			FS: base,
			realpath: func(path tspath.RootedPath) tspath.RootedPath {
				if _, isVirtual := virtual[path.AsString()]; isVirtual {
					realpathCalls.Add(1)
				}
				return base.Realpath(path)
			},
		}
		overlay := utils.NewOverlayVFS(counting, virtual)
		session, programFS := openParallelSessionProgramFS(t, root, overlay)
		for vPath := range virtual {
			if programFS.Stat(tspath.RootedPathFromAbsolute(vPath)) == nil {
				t.Fatalf("missing overlay Stat for %s", vPath)
			}
		}
		realpathCalls.Store(0)
		now := time.Now()
		marker := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "marker"))
		if err := session.FS().Chtimes(marker, now, now); err != nil {
			t.Fatal(err)
		}
		if got := realpathCalls.Load(); got != 0 {
			t.Fatalf("Chtimes on marker triggered %d backing Realpath calls across cached OverlayVFS paths, want 0", got)
		}
	})

	for _, kind := range []string{"symlink", "frozen-target"} {
		t.Run("portable Sys==nil FileInfo refreshes alias/"+kind, func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			writeProgramBuildFixture(t, root, map[string]string{"dep.ts": "export {};\n"})
			physical := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "dep.ts"))
			alias := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "alias.ts"))
			base := bundled.WrapFS(osvfs.FS())
			if kind == "symlink" {
				if err := os.Symlink("dep.ts", filepath.FromSlash(alias.AsString())); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			} else {
				var err error
				base, err = WithFrozenIO(base, nil, []target.File{{
					PathIdentity: rslintconfig.PathIdentity{
						Path:                alias.AsString(),
						CanonicalPath:       physical.AsString(),
						CanonicalParentPath: root,
					},
				}})
				if err != nil {
					t.Fatal(err)
				}
			}
			initial := time.Unix(1700000000, 0)
			updated := initial.Add(2 * time.Hour)
			if err := base.Chtimes(physical, initial, initial); err != nil {
				t.Fatal(err)
			}
			backing := &parallelProgramTestFS{
				FS: base,
				stat: func(path tspath.RootedPath) vfs.FileInfo {
					info := base.Stat(path)
					if info == nil {
						return nil
					}
					return syntheticComparableFileInfo{
						name:    info.Name(),
						size:    info.Size(),
						mode:    info.Mode(),
						modTime: info.ModTime(),
					}
				},
			}
			session, programFS := openParallelSessionProgramFS(t, root, backing)
			for _, p := range []tspath.RootedPath{alias, physical} {
				info := programFS.Stat(p)
				if info == nil || info.Sys() != nil || !info.ModTime().Equal(initial) {
					t.Fatalf("initial portable Stat(%s) = %v, want %s", p, info, initial)
				}
			}
			if err := session.FS().Chtimes(alias, updated, updated); err != nil {
				t.Fatal(err)
			}
			for _, p := range []tspath.RootedPath{alias, physical} {
				info := programFS.Stat(p)
				if info == nil || !info.ModTime().Equal(updated) {
					t.Fatalf("post-Chtimes portable Stat(%s) = %v, want %s", p, info, updated)
				}
			}
		})
	}

	for _, timing := range []string{"before-touch", "during-touch"} {
		t.Run("redirected symlink invalidates live target/"+timing, func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			writeProgramBuildFixture(t, root, map[string]string{"old.ts": "old", "new.ts": "new"})
			alias := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "link.ts"))
			oldPath := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "old.ts"))
			newPath := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "new.ts"))
			hostAlias := filepath.FromSlash(alias.AsString())
			if err := os.Symlink("old.ts", hostAlias); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			base := bundled.WrapFS(osvfs.FS())
			initial := time.Unix(1700000000, 0)
			updated := initial.Add(2 * time.Hour)
			for _, p := range []tspath.RootedPath{oldPath, newPath} {
				if err := base.Chtimes(p, initial, initial); err != nil {
					t.Fatal(err)
				}
			}
			entered := make(chan struct{})
			resume := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(resume) })
			defer unblock()

			backing := base
			if timing == "during-touch" {
				backing = &parallelProgramTestFS{
					FS: base,
					chtimes: func(path tspath.RootedPath, a, m time.Time) error {
						if path == alias {
							close(entered)
							<-resume
						}
						return base.Chtimes(path, a, m)
					},
				}
			}
			session, programFS := openParallelSessionProgramFS(t, root, backing)
			oldFile := tspath.RootedFilePathFromPath(oldPath)
			if !programFS.FileExists(oldFile) {
				t.Fatal("expected old.ts to exist")
			}
			for _, p := range []tspath.RootedPath{oldPath, newPath, alias} {
				if info := programFS.Stat(p); info == nil || !info.ModTime().Equal(initial) {
					t.Fatalf("unexpected initial Stat(%s): %v", p, info)
				}
			}
			redirectLink := func() {
				if err := os.Remove(hostAlias); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("new.ts", hostAlias); err != nil {
					t.Fatal(err)
				}
			}
			if timing == "before-touch" {
				redirectLink()
				if err := base.Remove(oldPath); err != nil {
					t.Fatal(err)
				}
				if err := session.FS().Chtimes(alias, updated, updated); err != nil {
					t.Fatal(err)
				}
				if exists, hasStat := programFS.FileExists(oldFile), programFS.Stat(oldPath) != nil; !exists || !hasStat {
					t.Fatalf("redirected link touch evicted former target old.ts: FileExists=%t Stat=%t", exists, hasStat)
				}
				if info := programFS.Stat(newPath); info == nil || !info.ModTime().Equal(updated) {
					t.Fatalf("new target mtime after redirect = %v, want %s", info, updated)
				}
			} else {
				done := make(chan error, 1)
				go func() { done <- session.FS().Chtimes(alias, updated, updated) }()
				<-entered
				if info := programFS.Stat(alias); info == nil || !info.ModTime().Equal(initial) {
					t.Fatalf("expected old mtime in flight, got %v", info)
				}
				redirectLink()
				unblock()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if info := programFS.Stat(newPath); info == nil || !info.ModTime().Equal(updated) {
					t.Fatalf("new target mtime after mid-Chtimes redirect = %v, want %s", info, updated)
				}
			}
		})
	}

	t.Run("layered OverlayVFS over WithFrozenIO uses backend file identity and unwraps decorators", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		writeProgramBuildFixture(t, root, map[string]string{"target.ts": "real target"})
		base := bundled.WrapFS(osvfs.FS())
		alias := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "alias.ts"))
		physical := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "target.ts"))
		frozen, err := WithFrozenIO(base, nil, []target.File{{
			PathIdentity: rslintconfig.PathIdentity{
				Path:                alias.AsString(),
				CanonicalPath:       physical.AsString(),
				CanonicalParentPath: root,
			},
		}})
		if err != nil {
			t.Fatal(err)
		}
		writeProgramBuildFixture(t, root, map[string]string{"alias.ts": "unrelated host file"})
		backing := utils.NewOverlayVFS(frozen, nil)
		initial := time.Unix(1700000000, 0)
		updated := initial.Add(2 * time.Hour)
		for _, p := range []tspath.RootedPath{alias, physical} {
			if err := base.Chtimes(p, initial, initial); err != nil {
				t.Fatal(err)
			}
		}
		rawTarget := base.Stat(physical)
		wrappedA := &decoratedStatFileInfo{FileInfo: rawTarget}
		wrappedB := taggedStatFileInfo{FileInfo: backing.Stat(alias), tags: []string{"layered"}}
		if !sameWindowsNativeFile(unwrapEmbeddedFileInfo(wrappedA), unwrapEmbeddedFileInfo(wrappedB)) {
			t.Fatal("expected unwrapEmbeddedFileInfo to preserve backend OS SameFile identity")
		}
		if sameWindowsNativeFile(unwrapEmbeddedFileInfo(base.Stat(alias)), unwrapEmbeddedFileInfo(wrappedB)) {
			t.Fatal("expected unrelated host alias.ts and frozen target.ts to remain distinct")
		}

		session, programFS := openParallelSessionProgramFS(t, root, backing)
		for _, p := range []tspath.RootedPath{alias, physical} {
			if info := programFS.Stat(p); info == nil || !info.ModTime().Equal(initial) {
				t.Fatalf("unexpected initial Stat(%s): %v", p, info)
			}
		}
		if err := session.FS().Chtimes(alias, updated, updated); err != nil {
			t.Fatal(err)
		}
		if info := programFS.Stat(physical); info == nil || !info.ModTime().Equal(updated) {
			t.Fatalf("layered VFS physical Stat = %v, want %s", info, updated)
		}
	})

	t.Run("reverse indexes clean up across 4 projected hard-link aliases", func(t *testing.T) {
		const names = 4
		root := tspath.NormalizePath(t.TempDir())
		writeProgramBuildFixture(t, root, map[string]string{"hard-0.ts": "export {};\n"})
		aliases := make([]tspath.RootedPath, names)
		physical := make([]tspath.RootedPath, names)
		files := make([]target.File, names)
		for i := range names {
			aliases[i] = tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, fmt.Sprintf("alias-%d.ts", i)))
			physical[i] = tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, fmt.Sprintf("hard-%d.ts", i)))
			if i > 0 {
				if err := os.Link(filepath.FromSlash(physical[0].AsString()), filepath.FromSlash(physical[i].AsString())); err != nil {
					t.Skipf("hard link unavailable: %v", err)
				}
			}
			files[i] = target.File{
				PathIdentity: rslintconfig.PathIdentity{
					Path:                aliases[i].AsString(),
					CanonicalPath:       physical[i].AsString(),
					CanonicalParentPath: root,
				},
			}
		}
		frozen, err := WithFrozenIO(bundled.WrapFS(osvfs.FS()), nil, files)
		if err != nil {
			t.Fatal(err)
		}
		session, programFS := openParallelSessionProgramFS(t, root, frozen)
		generation := programFS.(*parallelProgramFS).currentGeneration()
		for round := range 16 {
			for _, alias := range aliases {
				if programFS.Stat(alias) == nil {
					t.Fatalf("missing projected Stat(%s)", alias)
				}
			}
			ts := time.Unix(1700000000+int64(round), 0)
			if err := session.FS().Chtimes(aliases[0], ts, ts); err != nil {
				t.Fatal(err)
			}
		}
		generation.statMu.Lock()
		retained := len(generation.statPathsByID) + len(generation.statPathsByIOPath) + len(generation.statWindowsByAttr)
		cachedCount := generation.statCachedCount
		generation.statMu.Unlock()
		if cachedCount != 0 || retained != 0 {
			t.Fatalf("after eviction cachedCount=%d reverse-index buckets=%d, want both 0", cachedCount, retained)
		}
	})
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
