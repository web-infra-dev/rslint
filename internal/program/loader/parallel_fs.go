package loader

import (
	"os"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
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
	cached             *cachedvfs.FS
	realpathCache      sync.Map // exact tspath.RootedPath -> tspath.RootedPath or *realpathFlight
	statCache          sync.Map // exact tspath.RootedPath -> statCacheEntry
	statMu             sync.Mutex
	statSeq            uint64
	statCachedCount    int
	statInFlight       int
	statPathsByID      map[statFileID][]tspath.RootedPath
	statPathsByIOPath  map[tspath.RootedPath][]tspath.RootedPath
	statWindowsByAttr  map[windowsAttrKey][]tspath.RootedPath
	statPathEpoch      map[tspath.RootedPath]uint64
	statIDEpoch        map[statFileID]uint64
	statWindowsTouched []windowsTouchedEntry
}

type statIDKind uint8

const (
	statIDNone statIDKind = iota
	statIDNative
	statIDRealpath
)

type statFileID struct {
	kind statIDKind
	dev  uint64
	ino  uint64
	key  string
}

// windowsAttrKey buckets Windows native FileInfo entries by (CreationTime, FileSize)
// before verifying exact identity via os.SameFile.
type windowsAttrKey [2]uint64

type statIdentity struct {
	id          statFileID
	windowsInfo vfs.FileInfo
	winAttr     windowsAttrKey
	hasID       bool
}

type windowsTouchedEntry struct {
	seq     uint64
	winAttr windowsAttrKey
	info    vfs.FileInfo
}

type statCacheEntry struct {
	info        vfs.FileInfo
	ioPath      tspath.RootedPath
	id          statFileID
	windowsInfo vfs.FileInfo
	winAttr     windowsAttrKey
	hasID       bool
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
		case *utils.OverlayVFS:
			fs = wrapped.BaseFS()
		case *frozenFileSystem:
			return wrapped.ioRootedPath(path)
		case *frozenIdentityFS:
			return wrapped.ioRootedPath(path)
		default:
			return path
		}
	}
}

func resolveStatIdentity(fsys vfs.FS, path tspath.RootedPath, info vfs.FileInfo) statIdentity {
	if info == nil || utils.IsVirtualFileInfo(info) || bundled.IsBundled(path.AsString()) {
		return statIdentity{}
	}
	if ident, ok := osNativeStatIdentity(info); ok {
		return ident
	}
	if fsys != nil {
		if resolved := fsys.Realpath(path); resolved != "" {
			return statIdentity{
				id: statFileID{
					kind: statIDRealpath,
					key:  fsys.CaseSensitivity().Canonicalize(resolved.AsString()),
				},
				hasID: true,
			}
		}
	}
	return statIdentity{}
}

// unwrapEmbeddedFileInfo peels decorator structs (value or pointer) that embed
// an exported fs.FileInfo field so os.SameFile can inspect the underlying OS
// metadata even when a VFS layer wraps Stat results.
func unwrapEmbeddedFileInfo(info vfs.FileInfo) vfs.FileInfo {
	for info != nil {
		v := reflect.ValueOf(info)
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return nil
			}
			v = v.Elem()
		}
		if v.Kind() != reflect.Struct {
			return info
		}
		var next vfs.FileInfo
		for i := range v.NumField() {
			field := v.Type().Field(i)
			if !field.Anonymous {
				continue
			}
			fv := v.Field(i)
			if !fv.CanInterface() {
				continue
			}
			if inner, ok := fv.Interface().(vfs.FileInfo); ok && inner != nil {
				next = inner
				break
			}
		}
		if next == nil {
			return info
		}
		info = next
	}
	return nil
}

func sameWindowsNativeFile(a, b vfs.FileInfo) bool {
	if a == nil || b == nil {
		return false
	}
	return os.SameFile(a, b)
}

func unlinkStatReverseIndex[K comparable](index map[K][]tspath.RootedPath, key K, target tspath.RootedPath) {
	paths := index[key]
	if len(paths) == 0 {
		return
	}
	out := paths[:0]
	for _, p := range paths {
		if p != target {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		delete(index, key)
		return
	}
	clear(paths[len(out):])
	index[key] = out
}

func (f *parallelProgramFS) invalidateStat(path tspath.RootedPath) {
	generation := f.currentGeneration()
	ioTarget := statIOPath(f.FS, path)

	generation.statMu.Lock()
	if generation.statCachedCount == 0 && generation.statInFlight == 0 {
		generation.statMu.Unlock()
		return
	}
	needTargetStat := len(generation.statPathsByID) > 0 ||
		len(generation.statWindowsByAttr) > 0 ||
		generation.statInFlight > 0
	if !needTargetStat {
		generation.evictStatLocked(path, ioTarget, statIdentity{})
		generation.statMu.Unlock()
		return
	}
	generation.statMu.Unlock()

	targetIdent := resolveStatIdentity(f.FS, path, f.FS.Stat(path))

	generation.statMu.Lock()
	generation.evictStatLocked(path, ioTarget, targetIdent)
	generation.statMu.Unlock()
}

func (g *parallelFSGeneration) evictStatLocked(
	path tspath.RootedPath,
	ioTarget tspath.RootedPath,
	targetIdent statIdentity,
) {
	g.statSeq++
	seq := g.statSeq

	evictOne := func(key tspath.RootedPath) {
		prev, loaded := g.statCache.LoadAndDelete(key)
		if !loaded {
			return
		}
		g.statCachedCount--
		entry := mustStatCacheEntry(prev)
		if entry.hasID {
			unlinkStatReverseIndex(g.statPathsByID, entry.id, key)
		}
		if entry.windowsInfo != nil {
			unlinkStatReverseIndex(g.statWindowsByAttr, entry.winAttr, key)
		}
		if entry.ioPath != "" && entry.ioPath != key {
			unlinkStatReverseIndex(g.statPathsByIOPath, entry.ioPath, key)
		}
	}

	evictOne(path)
	if ioTarget != path {
		evictOne(ioTarget)
	}
	if aliases := g.statPathsByIOPath[ioTarget]; len(aliases) > 0 {
		delete(g.statPathsByIOPath, ioTarget)
		for _, alias := range aliases {
			evictOne(alias)
		}
	}
	if targetIdent.hasID {
		if aliases := g.statPathsByID[targetIdent.id]; len(aliases) > 0 {
			delete(g.statPathsByID, targetIdent.id)
			for _, alias := range aliases {
				evictOne(alias)
			}
		}
	}
	if targetIdent.windowsInfo != nil {
		if candidates := g.statWindowsByAttr[targetIdent.winAttr]; len(candidates) > 0 {
			var matched []tspath.RootedPath
			for _, candidate := range candidates {
				if actual, ok := g.statCache.Load(candidate); ok {
					if sameWindowsNativeFile(mustStatCacheEntry(actual).windowsInfo, targetIdent.windowsInfo) {
						matched = append(matched, candidate)
					}
				}
			}
			for _, alias := range matched {
				evictOne(alias)
			}
		}
	}

	if g.statInFlight > 0 {
		if g.statPathEpoch == nil {
			g.statPathEpoch = make(map[tspath.RootedPath]uint64)
		}
		g.statPathEpoch[path] = seq
		if ioTarget != "" {
			g.statPathEpoch[ioTarget] = seq
		}
		if targetIdent.hasID {
			if g.statIDEpoch == nil {
				g.statIDEpoch = make(map[statFileID]uint64)
			}
			g.statIDEpoch[targetIdent.id] = seq
		}
		if targetIdent.windowsInfo != nil {
			g.statWindowsTouched = append(g.statWindowsTouched, windowsTouchedEntry{
				seq:     seq,
				winAttr: targetIdent.winAttr,
				info:    targetIdent.windowsInfo,
			})
		}
	}
}

func (g *parallelFSGeneration) finishInFlightStatLocked() {
	g.statInFlight--
	if g.statInFlight == 0 {
		clear(g.statPathEpoch)
		clear(g.statIDEpoch)
		clear(g.statWindowsTouched)
		g.statWindowsTouched = g.statWindowsTouched[:0]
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
	ident := resolveStatIdentity(f.FS, path, info)
	ioPath := path
	if !utils.IsVirtualFileInfo(info) {
		ioPath = statIOPath(f.FS, path)
	}

	generation.statMu.Lock()
	stale := generation.statPathEpoch[path] > startSeq ||
		generation.statPathEpoch[ioPath] > startSeq ||
		(ident.hasID && generation.statIDEpoch[ident.id] > startSeq)
	if !stale && ident.windowsInfo != nil {
		for _, touched := range generation.statWindowsTouched {
			if touched.seq > startSeq &&
				touched.winAttr == ident.winAttr &&
				sameWindowsNativeFile(ident.windowsInfo, touched.info) {
				stale = true
				break
			}
		}
	}
	if !stale {
		if _, exists := generation.statCache.Load(path); !exists {
			generation.statCache.Store(path, statCacheEntry{
				info:        info,
				ioPath:      ioPath,
				id:          ident.id,
				windowsInfo: ident.windowsInfo,
				winAttr:     ident.winAttr,
				hasID:       ident.hasID,
			})
			generation.statCachedCount++
			if ident.hasID {
				if generation.statPathsByID == nil {
					generation.statPathsByID = make(map[statFileID][]tspath.RootedPath)
				}
				generation.statPathsByID[ident.id] = append(generation.statPathsByID[ident.id], path)
			}
			if ident.windowsInfo != nil {
				if generation.statWindowsByAttr == nil {
					generation.statWindowsByAttr = make(map[windowsAttrKey][]tspath.RootedPath)
				}
				generation.statWindowsByAttr[ident.winAttr] = append(generation.statWindowsByAttr[ident.winAttr], path)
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
