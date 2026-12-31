package loader

import (
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// parallelProgramFS adds metadata and single-flight Realpath caching only to
// views that do not already cache their observations. Views backed by a cached
// metadata layer (such as CachedFS / NewCachedDiskFS) delegate directly so
// Realpath is not double-cached across two sync.Maps. Source and BOM reads
// always go through the request VFS.
//
// Keys are deliberately left in the caller's path space. In particular, this
// layer never cleans, case-folds, or resolves a path before caching it, so
// lexical, casing, separator, UNC, symlink, and overlay identities remain the
// responsibility of the wrapped VFS.
type parallelProgramMetadata struct {
	vfs     *cachedvfs.FS
	entries collections.SyncMap[tspath.RootedDirectoryPath, hostfs.AccessibleDirectoryEntries]
}

type parallelProgramFS struct {
	*programMetadataFS
	metadata      atomic.Pointer[parallelProgramMetadata]
	realpathCache sync.Map // exact path -> tspath.RootedPath or pending path query
}

var (
	_ vfs.FS                              = (*parallelProgramFS)(nil)
	_ hostfs.AccessibleDirectoryEntriesFS = (*parallelProgramFS)(nil)
)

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
	if !hostfs.HasCachedMetadata(f.FS) {
		// Cache the observed result. The first lookup must still record any
		// missing file or directory that can affect diagnostic replay.
		f.metadata.Store(&parallelProgramMetadata{
			vfs: cachedvfs.From(f.programMetadataFS),
		})
	}
}

func (f *parallelProgramFS) metadataFS() vfs.FS {
	if cache := f.metadata.Load(); cache != nil {
		return cache.vfs
	}
	return f.programMetadataFS
}

func (f *parallelProgramFS) invalidate() {
	f.resetMetadata()
	if f.metadata.Load() != nil {
		// A pending Realpath can only publish by replacing its own flight.
		f.realpathCache.Clear()
	}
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
	return f.GetAccessibleEntriesWithCompleteness(path).Entries
}

func (f *parallelProgramFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) hostfs.AccessibleDirectoryEntries {
	if cache := f.metadata.Load(); cache != nil {
		if cached, ok := cache.entries.Load(path); ok {
			return cached
		}
		result := hostfs.GetAccessibleEntriesWithCompleteness(f.programMetadataFS, path)
		actual, _ := cache.entries.LoadOrStore(path, result)
		return actual
	}
	return hostfs.GetAccessibleEntriesWithCompleteness(f.programMetadataFS, path)
}

func (f *parallelProgramFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	return f.metadataFS().Stat(path)
}

func (f *parallelProgramFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	if f.metadata.Load() == nil {
		return f.programMetadataFS.Realpath(path)
	}
	return cachedPathQuery(&f.realpathCache, path, f.programMetadataFS.Realpath)
}

// cachedPathQuery coalesces concurrent reads of an exact path. Only a plain
// result survives the query. On panic, waiters retry instead of inheriting
// the failure or remaining blocked on the failed owner.
func cachedPathQuery[K comparable, V any](cache *sync.Map, path K, query func(K) V) V {
	for {
		if entry, ok := cache.Load(path); ok {
			if pending, ok := entry.(*sync.WaitGroup); ok {
				pending.Wait()
				continue
			}
			return entry.(V) //nolint:forcetypeassert // Each private map holds only pending reads and its query result type.
		}
		pending := new(sync.WaitGroup)
		pending.Add(1)
		if _, loaded := cache.LoadOrStore(path, pending); loaded {
			continue
		}
		completed := false
		defer func() {
			if !completed {
				cache.CompareAndDelete(path, pending)
			}
			pending.Done()
		}()
		value := query(path)
		// A write may have retired this lookup while the query was running.
		cache.CompareAndSwap(path, pending, value)
		completed = true
		return value
	}
}
