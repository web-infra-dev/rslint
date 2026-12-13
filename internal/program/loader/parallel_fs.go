package loader

import (
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// parallelProgramFS coalesces cold same-path Realpath queries. It adds
// metadata caching only to views that do not already cache their observations.
// Source and BOM reads always go through the request VFS.
//
// Keys are deliberately left in the caller's path space. In particular, this
// layer never cleans, case-folds, or resolves a path before caching it, so
// lexical, casing, separator, UNC, symlink, and overlay identities remain the
// responsibility of the wrapped VFS.
type parallelProgramFS struct {
	*programMetadataFS
	metadata      atomic.Pointer[cachedvfs.FS]
	realpathCache sync.Map // exact path -> tspath.RootedPath or *realpathFlight
}

type realpathFlight struct {
	ready     sync.WaitGroup
	value     tspath.RootedPath
	completed bool
}

var _ vfs.FS = (*parallelProgramFS)(nil)

func (f *programMetadataFS) enableParallel() *parallelProgramFS {
	if existing := f.parallelFS.Load(); existing != nil {
		return existing
	}
	view := &parallelProgramFS{programMetadataFS: f}
	view.resetMetadata()
	if f.parallelFS.CompareAndSwap(nil, view) {
		return view
	}
	return f.parallelFS.Load()
}

// Frozen projections change coordinates, but the underlying cache already
// stores the result for the projected path. Overlays, in contrast, can change
// existence and directory entries themselves.
func (f *parallelProgramFS) resetMetadata() {
	if !utils.HasCachedMetadata(f.FS) {
		f.metadata.Store(cachedvfs.From(f.FS))
	}
}

func (f *parallelProgramFS) metadataFS() vfs.FS {
	if cache := f.metadata.Load(); cache != nil {
		return cache
	}
	return f.FS
}

func (f *parallelProgramFS) invalidate() {
	f.resetMetadata()
	// A pending Realpath can only publish by replacing its own flight.
	f.realpathCache.Clear()
}

func (f *parallelProgramFS) SourceSnapshotFS() vfs.FS {
	return f.programMetadataFS
}

func (f *parallelProgramFS) FileExists(path tspath.RootedFilePath) bool {
	return f.metadataFS().FileExists(path)
}

func (f *parallelProgramFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	return f.metadataFS().DirectoryExists(path)
}

func (f *parallelProgramFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	return f.metadataFS().GetAccessibleEntries(path)
}

func (f *parallelProgramFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	return f.metadataFS().Stat(path)
}

func (f *parallelProgramFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	for {
		actual, ok := f.realpathCache.Load(path)
		if !ok {
			candidate := &realpathFlight{}
			candidate.ready.Add(1)
			var loaded bool
			actual, loaded = f.realpathCache.LoadOrStore(path, candidate)
			if !loaded {
				return f.queryAndPublishRealpath(path, candidate)
			}
		}
		if value, completed := completedRealpath(actual); completed {
			return value
		}
		flight := mustRealpathFlight(actual)
		flight.ready.Wait()
		if flight.completed {
			return flight.value
		}
		// A panicking owner removes its entry and releases waiters without
		// publishing a value. Retry so one waiter can become the next owner.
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

func (f *parallelProgramFS) queryAndPublishRealpath(
	path tspath.RootedPath,
	flight *realpathFlight,
) (value tspath.RootedPath) {
	completed := false
	defer func() {
		if !completed {
			// Preserve the panic while making the path immediately retryable
			// and ensuring concurrent waiters cannot be stranded.
			f.realpathCache.CompareAndDelete(path, flight)
			flight.ready.Done()
		}
	}()

	value = f.programMetadataFS.Realpath(path)
	flight.value = value
	flight.completed = true
	// Replace the transient flight with the plain value so warm reads have
	// the same one-lookup shape and retained allocation profile as cachedvfs.
	f.realpathCache.CompareAndSwap(path, flight, value)
	completed = true
	flight.ready.Done()
	return value
}
