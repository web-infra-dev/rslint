package loader

import (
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
	cached            *cachedvfs.FS
	realpathCache     sync.Map // exact tspath.RootedPath -> tspath.RootedPath or *realpathFlight
	statCache         sync.Map // exact tspath.RootedPath -> statCacheEntry
	statMu            sync.Mutex
	statSeq           uint64
	statCachedCount   int
	statInFlight      int
	statPathsByID     map[statFileID][]tspath.RootedPath
	statPathsByIOPath map[tspath.RootedPath][]tspath.RootedPath
	statPathEpoch     map[tspath.RootedPath]uint64
	statIDEpoch       map[statFileID]uint64
}

type statFileID struct {
	dev uint64
	ino uint64
}

type statCacheEntry struct {
	info   vfs.FileInfo
	ioPath tspath.RootedPath
	id     statFileID
	hasID  bool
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
	for {
		switch wrapped := fs.(type) {
		case *programMetadataFS:
			fs = wrapped.FS
		case *parallelProgramFS:
			fs = wrapped.FS
		case *frozenFileSystem:
			return wrapped.ioRootedPath(path)
		case *frozenIdentityFS:
			return wrapped.ioRootedPath(path)
		default:
			return path
		}
	}
}

func (f *parallelProgramFS) invalidateStat(path tspath.RootedPath) {
	generation := f.currentGeneration()
	ioTarget := statIOPath(f.FS, path)

	generation.statMu.Lock()
	if generation.statCachedCount == 0 && generation.statInFlight == 0 {
		generation.statMu.Unlock()
		return
	}
	var knownID statFileID
	var hasKnownID bool
	if actual, ok := generation.statCache.Load(path); ok {
		if entry := mustStatCacheEntry(actual); entry.hasID {
			knownID, hasKnownID = entry.id, true
		}
	}
	if !hasKnownID && ioTarget != path {
		if actual, ok := generation.statCache.Load(ioTarget); ok {
			if entry := mustStatCacheEntry(actual); entry.hasID {
				knownID, hasKnownID = entry.id, true
			}
		}
	}
	needTargetStat := !hasKnownID && (len(generation.statPathsByID) > 0 || generation.statInFlight > 0)
	if !needTargetStat {
		generation.evictStatLocked(path, ioTarget, knownID, hasKnownID)
		generation.statMu.Unlock()
		return
	}
	generation.statMu.Unlock()

	targetID, hasTargetID := osStatFileID(f.FS, path, f.FS.Stat(path))

	generation.statMu.Lock()
	generation.evictStatLocked(path, ioTarget, targetID, hasTargetID)
	generation.statMu.Unlock()
}

func (g *parallelFSGeneration) evictStatLocked(
	path tspath.RootedPath,
	ioTarget tspath.RootedPath,
	targetID statFileID,
	hasTargetID bool,
) {
	g.statSeq++
	seq := g.statSeq

	var ids [2]statFileID
	idCount := 0
	addID := func(id statFileID) {
		for i := range idCount {
			if ids[i] == id {
				return
			}
		}
		if idCount < len(ids) {
			ids[idCount] = id
			idCount++
		}
	}
	if hasTargetID {
		addID(targetID)
	}

	var ioRoots [2]tspath.RootedPath
	ioRootCount := 0
	addIORoot := func(root tspath.RootedPath) {
		if root == "" {
			return
		}
		for i := range ioRootCount {
			if ioRoots[i] == root {
				return
			}
		}
		if ioRootCount < len(ioRoots) {
			ioRoots[ioRootCount] = root
			ioRootCount++
		}
	}
	addIORoot(ioTarget)

	evictOne := func(key tspath.RootedPath) {
		if prev, loaded := g.statCache.LoadAndDelete(key); loaded {
			g.statCachedCount--
			entry := mustStatCacheEntry(prev)
			if entry.hasID {
				addID(entry.id)
			}
			if entry.ioPath != "" && entry.ioPath != key {
				addIORoot(entry.ioPath)
			}
		}
	}

	evictOne(path)
	if ioTarget != path {
		evictOne(ioTarget)
	}
	for i := range ioRootCount {
		root := ioRoots[i]
		if aliases := g.statPathsByIOPath[root]; len(aliases) > 0 {
			delete(g.statPathsByIOPath, root)
			for _, alias := range aliases {
				evictOne(alias)
			}
		}
	}
	for i := range idCount {
		id := ids[i]
		if aliases := g.statPathsByID[id]; len(aliases) > 0 {
			delete(g.statPathsByID, id)
			for _, alias := range aliases {
				evictOne(alias)
			}
		}
	}
	for i := range ioRootCount {
		root := ioRoots[i]
		if aliases := g.statPathsByIOPath[root]; len(aliases) > 0 {
			delete(g.statPathsByIOPath, root)
			for _, alias := range aliases {
				evictOne(alias)
			}
		}
	}

	if g.statInFlight > 0 {
		if g.statPathEpoch == nil {
			g.statPathEpoch = make(map[tspath.RootedPath]uint64)
		}
		g.statPathEpoch[path] = seq
		for i := range ioRootCount {
			g.statPathEpoch[ioRoots[i]] = seq
		}
		if idCount > 0 {
			if g.statIDEpoch == nil {
				g.statIDEpoch = make(map[statFileID]uint64)
			}
			for i := range idCount {
				g.statIDEpoch[ids[i]] = seq
			}
		}
	}
}

func (g *parallelFSGeneration) finishInFlightStatLocked() {
	g.statInFlight--
	if g.statInFlight == 0 {
		clear(g.statPathEpoch)
		clear(g.statIDEpoch)
	}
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
		return mustStatCacheEntry(actual).info
	}

	generation.statMu.Lock()
	if actual, ok := generation.statCache.Load(path); ok {
		generation.statMu.Unlock()
		return mustStatCacheEntry(actual).info
	}
	startSeq := generation.statSeq
	generation.statInFlight++
	generation.statMu.Unlock()

	completed := false
	defer func() {
		if !completed {
			generation.statMu.Lock()
			generation.finishInFlightStatLocked()
			generation.statMu.Unlock()
		}
	}()

	info := f.FS.Stat(path)
	id, hasID := osStatFileID(f.FS, path, info)
	ioPath := statIOPath(f.FS, path)

	generation.statMu.Lock()
	stale := generation.statPathEpoch[path] > startSeq ||
		generation.statPathEpoch[ioPath] > startSeq ||
		(hasID && generation.statIDEpoch[id] > startSeq)
	if !stale {
		if _, exists := generation.statCache.Load(path); !exists {
			generation.statCache.Store(path, statCacheEntry{
				info:   info,
				ioPath: ioPath,
				id:     id,
				hasID:  hasID,
			})
			generation.statCachedCount++
			if hasID {
				if generation.statPathsByID == nil {
					generation.statPathsByID = make(map[statFileID][]tspath.RootedPath)
				}
				generation.statPathsByID[id] = append(generation.statPathsByID[id], path)
			}
			if ioPath != path {
				if generation.statPathsByIOPath == nil {
					generation.statPathsByIOPath = make(map[tspath.RootedPath][]tspath.RootedPath)
				}
				generation.statPathsByIOPath[ioPath] = append(generation.statPathsByIOPath[ioPath], path)
			}
		}
	}
	generation.finishInFlightStatLocked()
	completed = true
	generation.statMu.Unlock()
	return info
}

func mustStatCacheEntry(value any) statCacheEntry {
	entry, ok := value.(statCacheEntry)
	if !ok {
		panic("parallel Program stat cache contains an unexpected value")
	}
	return entry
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
