package loader

import (
	"sync"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// parallelProgramFS caches existence, directory listing, and stat metadata
// across concurrent TypeScript Program builds and coalesces cold same-path
// Realpath queries. ReadFile, SourceSnapshotFS, and ReadSourceBOM bypass the
// metadata cache and delegate directly to the wrapped request VFS.
//
// Keys are deliberately left in the caller's path space. In particular, this
// layer never cleans, case-folds, or resolves a path before caching it, so
// lexical, casing, separator, UNC, symlink, and overlay identities remain the
// responsibility of the wrapped VFS.
type parallelProgramFS struct {
	vfs.FS
	cached        *cachedvfs.FS
	realpathCache sync.Map // exact path string -> string or *realpathFlight
}

type realpathFlight struct {
	ready     sync.WaitGroup
	value     tspath.RootedPath
	completed bool
}

var _ vfs.FS = (*parallelProgramFS)(nil)

func newParallelProgramFS(fs vfs.FS) *parallelProgramFS {
	return &parallelProgramFS{
		FS:     fs,
		cached: cachedvfs.From(fs),
	}
}

func (f *parallelProgramFS) SourceSnapshotFS() vfs.FS {
	return f.FS
}

// ReadSourceBOM forwards to the wrapped VFS. Embedding vfs.FS promotes only
// that interface's methods, so this layer has to pass [BOMSource] through by
// hand or every overlay identity below it becomes invisible.
func (f *parallelProgramFS) ReadSourceBOM(path string) (bool, error) {
	return utils.ReadSourceBOM(f.FS, path)
}

func (f *parallelProgramFS) FileExists(path tspath.RootedFilePath) bool {
	return f.cached.FileExists(path)
}

func (f *parallelProgramFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	return f.cached.DirectoryExists(path)
}

func (f *parallelProgramFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	return f.cached.GetAccessibleEntries(path)
}

func (f *parallelProgramFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	return f.cached.Stat(path)
}

func (f *parallelProgramFS) clearCache() {
	f.cached.ClearCache()
	f.realpathCache.Clear()
}

func (f *parallelProgramFS) WriteFile(path tspath.RootedFilePath, data string) error {
	f.clearCache()
	defer f.clearCache()
	return f.FS.WriteFile(path, data)
}

func (f *parallelProgramFS) AppendFile(path tspath.RootedFilePath, data string) error {
	f.clearCache()
	defer f.clearCache()
	return f.FS.AppendFile(path, data)
}

func (f *parallelProgramFS) Remove(path tspath.RootedPath) error {
	f.clearCache()
	defer f.clearCache()
	return f.FS.Remove(path)
}

func (f *parallelProgramFS) Chtimes(path tspath.RootedPath, aTime time.Time, mTime time.Time) error {
	f.clearCache()
	defer f.clearCache()
	return f.FS.Chtimes(path, aTime, mTime)
}

func (f *parallelProgramFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	for {
		if cached, ok := f.realpathCache.Load(path); ok {
			if value, completed := completedRealpath(cached); completed {
				return value
			}
			flight := mustRealpathFlight(cached)
			flight.ready.Wait()
			if flight.completed {
				return flight.value
			}
			// A panicking owner removes its entry and releases waiters without
			// publishing a value. Retry so one waiter can become the next owner.
			continue
		}

		candidate := &realpathFlight{}
		candidate.ready.Add(1)
		actual, loaded := f.realpathCache.LoadOrStore(path, candidate)
		if !loaded {
			return f.queryAndPublishRealpath(path, candidate)
		}
		if value, completed := completedRealpath(actual); completed {
			return value
		}
		flight := mustRealpathFlight(actual)
		flight.ready.Wait()
		if flight.completed {
			return flight.value
		}
	}
}

func completedRealpath(value any) (tspath.RootedPath, bool) {
	result, ok := value.(tspath.RootedPath)
	return result, ok
}

func mustRealpathFlight(value any) *realpathFlight {
	flight, ok := value.(*realpathFlight)
	if !ok {
		panic("parallel Program realpath cache contains an unexpected value")
	}
	return flight
}

func (f *parallelProgramFS) queryAndPublishRealpath(path tspath.RootedPath, flight *realpathFlight) (value tspath.RootedPath) {
	completed := false
	defer func() {
		if !completed {
			// Preserve the panic while making the path immediately retryable
			// and ensuring concurrent waiters cannot be stranded.
			f.realpathCache.CompareAndDelete(path, flight)
			flight.ready.Done()
		}
	}()

	value = f.FS.Realpath(path)
	flight.value = value
	flight.completed = true
	// Replace the transient flight with the plain value so warm reads have
	// the same one-lookup shape and retained allocation profile as cachedvfs.
	// CompareAndSwap prevents an in-flight query from repopulating a cleared cache.
	f.realpathCache.CompareAndSwap(path, flight, value)
	completed = true
	flight.ready.Done()
	return value
}
