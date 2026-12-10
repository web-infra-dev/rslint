package loader

import (
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// parallelProgramFS caches existence, directory listing, and stat metadata
// across concurrent TypeScript Program builds and coalesces cold same-path
// Realpath queries within the active source generation. ReadFile,
// SourceSnapshotFS, and ReadSourceBOM bypass the metadata cache and delegate
// directly to the wrapped request VFS.
//
// Keys are deliberately left in the caller's path space. In particular, this
// layer never cleans, case-folds, or resolves a path before caching it, so
// lexical, casing, separator, UNC, symlink, and overlay identities remain the
// responsibility of the wrapped VFS.
type parallelProgramFS struct {
	vfs.FS
	generation atomic.Pointer[parallelFSGeneration]
}

type parallelFSGeneration struct {
	cached        *cachedvfs.FS
	realpathCache sync.Map // exact tspath.RootedPath -> tspath.RootedPath or *realpathFlight
	statCache     sync.Map // exact tspath.RootedPath -> statCacheEntry or statToken
	statSeq       atomic.Uint64
}

type statToken uint64

type statCacheEntry struct {
	info vfs.FileInfo
}

type realpathFlight struct {
	ready     sync.WaitGroup
	value     tspath.RootedPath
	completed bool
}

var _ vfs.FS = (*parallelProgramFS)(nil)

func newParallelProgramFS(fs vfs.FS) *parallelProgramFS {
	result := &parallelProgramFS{FS: fs}
	result.generation.Store(newParallelFSGeneration(fs))
	return result
}

func newParallelFSGeneration(fs vfs.FS) *parallelFSGeneration {
	return &parallelFSGeneration{
		cached: cachedvfs.From(fs),
	}
}

func (f *parallelProgramFS) currentGeneration() *parallelFSGeneration {
	for {
		if generation := f.generation.Load(); generation != nil {
			return generation
		}
		generation := newParallelFSGeneration(f.FS)
		if f.generation.CompareAndSwap(nil, generation) {
			return generation
		}
	}
}

func (f *parallelProgramFS) invalidate() {
	f.generation.Store(newParallelFSGeneration(f.FS))
}

func statIOPath(fs vfs.FS, path tspath.RootedPath) tspath.RootedPath {
	if meta, ok := fs.(*programMetadataFS); ok {
		fs = meta.FS
	}
	switch frozen := fs.(type) {
	case *frozenFileSystem:
		return frozen.ioRootedPath(path)
	case *frozenIdentityFS:
		return frozen.ioRootedPath(path)
	default:
		return path
	}
}

func (f *parallelProgramFS) invalidateStat(path tspath.RootedPath) {
	generation := f.currentGeneration()
	ioTarget := statIOPath(f.FS, path)
	var (
		targetInfoLoaded bool
		targetInfo       vfs.FileInfo
		targetRealLoaded bool
		targetRealKey    string
	)
	loadTargetInfo := func() vfs.FileInfo {
		if !targetInfoLoaded {
			targetInfoLoaded = true
			targetInfo = f.FS.Stat(path)
		}
		return targetInfo
	}
	loadTargetRealKey := func() string {
		if !targetRealLoaded {
			targetRealLoaded = true
			if resolved := f.FS.Realpath(path); resolved != "" {
				targetRealKey = f.FS.CaseSensitivity().Canonicalize(resolved.AsString())
			}
		}
		return targetRealKey
	}

	generation.statCache.Range(func(k, v any) bool {
		if _, isToken := v.(statToken); isToken {
			generation.statCache.Delete(k)
			return true
		}
		key, ok := k.(tspath.RootedPath)
		if !ok {
			return true
		}
		if key == path || statIOPath(f.FS, key) == ioTarget {
			generation.statCache.Delete(k)
			return true
		}
		cached, ok := v.(statCacheEntry)
		if !ok || cached.info == nil {
			return true
		}
		info := loadTargetInfo()
		if info == nil {
			return true
		}
		if cached.info == info || os.SameFile(cached.info, info) {
			generation.statCache.Delete(k)
			return true
		}
		if cached.info.Sys() == nil || info.Sys() == nil {
			if wantReal := loadTargetRealKey(); wantReal != "" {
				if keyReal := f.FS.Realpath(key); keyReal != "" &&
					f.FS.CaseSensitivity().Canonicalize(keyReal.AsString()) == wantReal {
					generation.statCache.Delete(k)
				}
			}
		}
		return true
	})
}

func (f *parallelProgramFS) mutateAll(op func(vfs.FS) error) error {
	if meta, ok := f.FS.(*programMetadataFS); ok {
		return meta.mutateAllFrom(f, op)
	}
	f.invalidate()
	defer f.invalidate()
	return op(f.FS)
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
	return f.currentGeneration().cached.FileExists(path)
}

func (f *parallelProgramFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	return f.currentGeneration().cached.DirectoryExists(path)
}

func (f *parallelProgramFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	return f.currentGeneration().cached.GetAccessibleEntries(path)
}

func (f *parallelProgramFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	generation := f.currentGeneration()
	if actual, ok := generation.statCache.Load(path); ok {
		if cached, ok := actual.(statCacheEntry); ok {
			return cached.info
		}
	}
	token := statToken(generation.statSeq.Add(1))
	actual, loaded := generation.statCache.LoadOrStore(path, token)
	if loaded {
		if cached, ok := actual.(statCacheEntry); ok {
			return cached.info
		}
		token = mustStatToken(actual)
	}
	info := f.FS.Stat(path)
	generation.statCache.CompareAndSwap(path, token, statCacheEntry{info: info})
	return info
}

func mustStatToken(value any) statToken {
	token, ok := value.(statToken)
	if !ok {
		panic("parallel Program stat cache contains an unexpected value")
	}
	return token
}

func (f *parallelProgramFS) WriteFile(path tspath.RootedFilePath, data string) error {
	return f.mutateAll(func(fs vfs.FS) error {
		return fs.WriteFile(path, data)
	})
}

func (f *parallelProgramFS) AppendFile(path tspath.RootedFilePath, data string) error {
	return f.mutateAll(func(fs vfs.FS) error {
		return fs.AppendFile(path, data)
	})
}

func (f *parallelProgramFS) Remove(path tspath.RootedPath) error {
	return f.mutateAll(func(fs vfs.FS) error {
		return fs.Remove(path)
	})
}

func (f *parallelProgramFS) Chtimes(path tspath.RootedPath, aTime time.Time, mTime time.Time) error {
	if meta, ok := f.FS.(*programMetadataFS); ok {
		return meta.chtimesFrom(f, path, aTime, mTime)
	}
	f.invalidateStat(path)
	defer f.invalidateStat(path)
	return f.FS.Chtimes(path, aTime, mTime)
}

func (f *parallelProgramFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	generation := f.currentGeneration()
	for {
		actual, ok := generation.realpathCache.Load(path)
		if !ok {
			candidate := &realpathFlight{}
			candidate.ready.Add(1)
			var loaded bool
			actual, loaded = generation.realpathCache.LoadOrStore(path, candidate)
			if !loaded {
				return f.queryAndPublishRealpath(generation, path, candidate)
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
	generation *parallelFSGeneration,
	path tspath.RootedPath,
	flight *realpathFlight,
) (value tspath.RootedPath) {
	completed := false
	defer func() {
		if !completed {
			// Preserve the panic while making the path immediately retryable
			// and ensuring concurrent waiters cannot be stranded.
			generation.realpathCache.CompareAndDelete(path, flight)
			flight.ready.Done()
		}
	}()

	value = f.FS.Realpath(path)
	flight.value = value
	flight.completed = true
	// Replace the transient flight with the plain value so warm reads have
	// the same one-lookup shape and retained allocation profile as cachedvfs.
	generation.realpathCache.CompareAndSwap(path, flight, value)
	completed = true
	flight.ready.Done()
	return value
}
