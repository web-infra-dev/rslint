package hostfs

import (
	"encoding/binary"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/zeebo/xxh3"
	"golang.org/x/sys/cpu"
)

// diskReadSemaphore bounds concurrent raw disk reads to match osvfs's read
// semaphore (128), preventing file descriptor exhaustion during parallel
// Program loading.
var diskReadSemaphore = make(chan struct{}, 128)

// NewDiskFSWithBOM returns a fresh OS-backed [vfs.FS] that captures each file's
// byte order mark during ReadFile and implements [BOMSource]. Recorded BOM
// observations live only for the returned instance's lifetime; create a fresh
// instance per lint run or request so state stays bounded and never leaks
// across unrelated disk generations.
func NewDiskFSWithBOM() vfs.FS {
	return newBOMTrackingDiskFS(osvfs.FS(), nil)
}

// SourceView owns request-local observations or projects a view that does.
// Advancing a view preserves earlier readers. Writes also notify the active
// view when it differs from the one used by the writer.
type SourceView interface {
	vfs.FS
	NextSourceFS() vfs.FS
	InvalidateSourceFS(timestampsOnly bool)
}

// NextSourceFS preserves the lifetime and semantics of custom filesystems.
func NextSourceFS(fsys vfs.FS) vfs.FS {
	if view, ok := fsys.(SourceView); ok {
		return view.NextSourceFS()
	}
	return fsys
}

// InvalidateSourceFS marks a write made through a different view.
func InvalidateSourceFS(fsys vfs.FS, timestampsOnly bool) {
	if view, ok := fsys.(SourceView); ok {
		view.InvalidateSourceFS(timestampsOnly)
	}
}

// HasCachedMetadata reports whether file and directory metadata are already
// cached for this view. A content overlay supplies its own observations.
func HasCachedMetadata(fsys vfs.FS) bool {
	view, ok := fsys.(interface{ HasCachedMetadata() bool })
	return ok && view.HasCachedMetadata()
}

// CachedFS caches a request's filesystem observations while preserving BOMs.
func CachedFS(base vfs.FS) vfs.FS {
	osBacked := isOSBackedStatFS(base)
	f := &cachedBOMSourceFS{
		FS:                   base,
		unifyStat:            osBacked,
		hierarchicalRealpath: osBacked,
	}
	f.reset(false)
	return f
}

// isOSBackedStatFS reports whether base delegates Stat, FileExists, and
// DirectoryExists directly to osvfs.FS() (where FileExists and DirectoryExists
// derive strictly from Stat), allowing all three to share one cached Stat
// outcome without altering custom VFS overrides.
func isOSBackedStatFS(base vfs.FS) bool {
	if base == nil {
		return false
	}
	if base == osvfs.FS() {
		return true
	}
	if tracker, ok := base.(*bomTrackingDiskFS); ok {
		return tracker != nil && tracker.FS == osvfs.FS()
	}
	return false
}

// BundledFS wraps base with [bundled.WrapFS] while preserving [BOMSource].
// Embedded bundled library paths report no BOM without consulting disk or base.
func BundledFS(base vfs.FS) vfs.FS {
	return &bundledBOMSourceFS{
		FS:   bundled.WrapFS(base),
		base: base,
	}
}

// NewCachedDiskFS returns a fresh bundled, metadata-cached OS filesystem that
// captures byte order marks on ReadFile and preserves [BOMSource] across every
// wrapper layer.
func NewCachedDiskFS() vfs.FS {
	return BundledFS(CachedFS(NewDiskFSWithBOM()))
}

// ReadDiskFileWithBOM reads an OS disk file once, decodes its text with the
// same UTF-8/UTF-16 handling as [NewDiskFSWithBOM], and preserves a leading
// encoding byte order mark in the returned string without allocating a tracking
// filesystem.
func ReadDiskFileWithBOM(path string) (string, bool) {
	_, rootName, rest, _ := splitDiskPath(path)
	b, err := readDiskFileBytes(rootName, rest)
	if err != nil {
		return "", false
	}
	contents, hasBOM := decodeSourceBytes(b)
	if hasBOM {
		return utils.BOM + contents, true
	}
	return contents, true
}

const bomShardCount = 64

// bomGeneration holds one invalidation epoch of sharded BOM observations.
// Swapping the generation pointer on writes/invalidations keeps concurrent
// readers lock-free on epoch checks and prevents in-flight reads from an
// earlier generation from contaminating a newer one.
type bomGeneration struct {
	shards [bomShardCount]bomShard
}

type bomShard struct {
	mu           sync.RWMutex
	hasBOMByPath map[string]bool
	_            cpu.CacheLinePad
}

func bomShardIndex(key string) uint64 {
	return xxh3.HashString(key) & (bomShardCount - 1)
}

func (g *bomGeneration) load(key string) (bool, bool) {
	shard := &g.shards[bomShardIndex(key)]
	shard.mu.RLock()
	hasBOM, ok := shard.hasBOMByPath[key]
	shard.mu.RUnlock()
	return hasBOM, ok
}

func (g *bomGeneration) store(key string, hasBOM bool) {
	shard := &g.shards[bomShardIndex(key)]
	shard.mu.RLock()
	if existing, ok := shard.hasBOMByPath[key]; ok && existing == hasBOM {
		shard.mu.RUnlock()
		return
	}
	shard.mu.RUnlock()

	shard.mu.Lock()
	if shard.hasBOMByPath == nil {
		shard.hasBOMByPath = make(map[string]bool)
	}
	if existing, ok := shard.hasBOMByPath[key]; !ok || existing != hasBOM {
		// Clone on both insert and flag update: Go map assignment may replace
		// the stored key header with the caller's slice and pin its backing buffer.
		shard.hasBOMByPath[strings.Clone(key)] = hasBOM
	}
	shard.mu.Unlock()
}

func (g *bomGeneration) delete(key string) {
	shard := &g.shards[bomShardIndex(key)]
	shard.mu.RLock()
	_, exists := shard.hasBOMByPath[key]
	shard.mu.RUnlock()
	if !exists {
		return
	}

	shard.mu.Lock()
	delete(shard.hasBOMByPath, key)
	shard.mu.Unlock()
}

type bomTrackingDiskFS struct {
	vfs.FS
	readRaw func(rootName string, rest string) ([]byte, error)

	gen atomic.Pointer[bomGeneration]
}

var (
	_ vfs.FS                       = (*bomTrackingDiskFS)(nil)
	_ utils.BOMSource              = (*bomTrackingDiskFS)(nil)
	_ AccessibleDirectoryEntriesFS = (*bomTrackingDiskFS)(nil)
	_ overlayProbeFS               = (*bomTrackingDiskFS)(nil)
)

func newBOMTrackingDiskFS(
	base vfs.FS,
	readRaw func(rootName string, rest string) ([]byte, error),
) *bomTrackingDiskFS {
	return &bomTrackingDiskFS{
		FS:      base,
		readRaw: readRaw,
	}
}

func (f *bomTrackingDiskFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	normalized, rootName, rest, rootLen := splitDiskPath(path.AsString())

	gen := f.ensureGen()
	b, err := f.readBytes(rootName, rest)
	key := normalizedPathKey(normalized, rootLen)
	if err != nil {
		// Drop any previously recorded BOM if a subsequent read fails within
		// the same generation, and do not cache failures so fallback
		// ReadSourceBOM preserves real errors.
		if gen != nil && f.gen.Load() == gen {
			gen.delete(key)
		}
		return "", false
	}

	contents, hasBOM := decodeSourceBytes(b)
	if gen != nil && f.gen.Load() == gen {
		gen.store(key, hasBOM)
	}
	return contents, true
}

func (f *bomTrackingDiskFS) NextSourceFS() vfs.FS {
	return newBOMTrackingDiskFS(f.FS, f.readRaw)
}

func (f *bomTrackingDiskFS) InvalidateSourceFS(timestampsOnly bool) {
	if !timestampsOnly {
		f.invalidate()
	}
}

func (f *bomTrackingDiskFS) ReadSourceBOM(path string) (bool, error) {
	if gen := f.gen.Load(); gen != nil {
		if hasBOM, ok := gen.load(f.pathKey(path)); ok {
			return hasBOM, nil
		}
	}
	return utils.ReadSourceBOM(f.FS, path)
}

func (f *bomTrackingDiskFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) AccessibleDirectoryEntries {
	if f == nil {
		return AccessibleDirectoryEntries{}
	}
	return getAccessibleEntriesComplete(f.FS, path)
}

func (f *bomTrackingDiskFS) probeOverlay(depth int, state *overlayProbeState) bool {
	if f == nil {
		return false
	}
	return probeOverlay(f.FS, depth+1, state)
}

// Writes and removals invalidate the tracked generation both before and after
// the mutation so concurrent in-flight reads from an earlier epoch cannot
// publish stale observations, symlink or hard-link aliases do not retain stale
// BOM entries, and relative removals evict cached absolute keys.
func (f *bomTrackingDiskFS) WriteFile(path tspath.RootedFilePath, data string) error {
	f.invalidate()
	defer f.invalidate()
	return f.FS.WriteFile(path, data)
}

func (f *bomTrackingDiskFS) AppendFile(path tspath.RootedFilePath, data string) error {
	f.invalidate()
	defer f.invalidate()
	return f.FS.AppendFile(path, data)
}

func (f *bomTrackingDiskFS) Remove(path tspath.RootedPath) error {
	f.invalidate()
	defer f.invalidate()
	return f.FS.Remove(path)
}

func (f *bomTrackingDiskFS) readBytes(rootName string, rest string) ([]byte, error) {
	if f.readRaw != nil {
		return f.readRaw(rootName, rest)
	}
	return readDiskFileBytes(rootName, rest)
}

func splitDiskPath(path string) (normalized string, rootName string, rest string, rootLen int) {
	normalized = tspath.NormalizePath(path)
	rootLen = diskRootLength(normalized)
	rootName = normalized[:rootLen]
	rest = tspath.RemoveTrailingDirectorySeparator(normalized[rootLen:])
	if rest == "" {
		rest = "."
	}
	return normalized, rootName, rest, rootLen
}

func normalizedPathKey(normalized string, rootLen int) string {
	p := NormalizeAbsoluteDrive(normalized)
	if len(p) > rootLen {
		p = tspath.RemoveTrailingDirectorySeparator(p)
	}
	return p
}

func readDiskFileBytes(rootName string, rest string) ([]byte, error) {
	diskReadSemaphore <- struct{}{}
	defer func() { <-diskReadSemaphore }()
	return fs.ReadFile(os.DirFS(rootName), rest)
}

// pathKey preserves exact directory and file name casing while normalizing
// separators, dot segments, and Windows drive letters. This prevents distinct
// sibling files on a case-sensitive volume mounted on a case-insensitive host
// (such as a case-sensitive volume mounted on macOS) from overwriting each
// other's cached BOM; alternate-case queries on case-insensitive volumes safely
// miss the cache and fall back to ReadSourceBOM(f.FS, path).
func (f *bomTrackingDiskFS) pathKey(path string) string {
	p := ExactPathID(path)
	if len(p) > tspath.GetRootLength(p) {
		p = tspath.RemoveTrailingDirectorySeparator(p)
	}
	return p
}

func (f *bomTrackingDiskFS) ensureGen() *bomGeneration {
	if gen := f.gen.Load(); gen != nil {
		return gen
	}
	candidate := new(bomGeneration)
	if f.gen.CompareAndSwap(nil, candidate) {
		return candidate
	}
	return f.gen.Load()
}

func (f *bomTrackingDiskFS) invalidate() {
	f.gen.Store(nil)
}

// diskRootLength matches typescript-go/tsc/internal/vfs/internal.RootLength.
func diskRootLength(normalized string) int {
	l := tspath.GetEncodedRootLength(normalized)
	if l == 0 {
		panic(fmt.Sprintf("vfs: path %q is not absolute", normalized))
	}
	if l < 0 {
		return ^l
	}
	return l
}

// decodeSourceBytes mirrors typescript-go/tsc/internal/vfs/internal.decodeBytes
// and internal/utils.readBOMHeader so ReadFile and BOM tracking stay in exact
// parity for UTF-8, UTF-16LE, UTF-16BE, and unmarked inputs.
//
// Caller transfers ownership of b; b must not be mutated after this call.
func decodeSourceBytes(b []byte) (contents string, hasBOM bool) {
	if len(b) == 0 {
		return "", false
	}
	if len(b) >= 2 {
		switch {
		case b[0] == 0xFF && b[1] == 0xFE:
			return decodeUTF16(b[2:], binary.LittleEndian), true
		case b[0] == 0xFE && b[1] == 0xFF:
			return decodeUTF16(b[2:], binary.BigEndian), true
		}
	}
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		if len(b) == 3 {
			return "", true
		}
		return unsafe.String(&b[3], len(b)-3), true
	}
	return unsafe.String(&b[0], len(b)), false
}

func decodeUTF16(b []byte, order binary.ByteOrder) string {
	n := len(b) / 2
	if n == 0 {
		return ""
	}
	ints := make([]uint16, n)
	for i := range n {
		ints[i] = order.Uint16(b[i*2:])
	}
	return string(utf16.Decode(ints))
}

func singleFlightQuery[K comparable, V any](cache *sync.Map, key K, cloneKey func(K) K, query func(K) V) V {
	for {
		if entry, ok := cache.Load(key); ok {
			if pending, ok := entry.(*sync.WaitGroup); ok {
				pending.Wait()
				continue
			}
			return entry.(V) //nolint:forcetypeassert // Each private map holds only pending flights and its query result type.
		}
		clonedKey := cloneKey(key)
		pending := new(sync.WaitGroup)
		pending.Add(1)
		if _, loaded := cache.LoadOrStore(clonedKey, pending); loaded {
			continue
		}
		completed := false
		defer func() {
			if !completed {
				cache.CompareAndDelete(clonedKey, pending)
			}
			pending.Done()
		}()
		value := query(clonedKey)
		cache.CompareAndSwap(clonedKey, pending, value)
		completed = true
		return value
	}
}

func cloneRootedPath(p tspath.RootedPath) tspath.RootedPath {
	return tspath.RootedPath(strings.Clone(p.AsString()))
}

func cloneRootedDirectoryPath(p tspath.RootedDirectoryPath) tspath.RootedDirectoryPath {
	return tspath.RootedDirectoryPath(strings.Clone(p.AsString()))
}

type cachedPathGeneration struct {
	cache sync.Map // tspath.RootedPath -> tspath.RootedPath or *sync.WaitGroup
}

func (g *cachedPathGeneration) loadCompleted(path tspath.RootedPath) (tspath.RootedPath, bool) {
	if entry, ok := g.cache.Load(path); ok {
		if resolved, ok := entry.(tspath.RootedPath); ok {
			return resolved, true
		}
	}
	return "", false
}

func (g *cachedPathGeneration) query(path tspath.RootedPath, fn func(tspath.RootedPath) tspath.RootedPath) tspath.RootedPath {
	return singleFlightQuery(&g.cache, path, cloneRootedPath, fn)
}

func (g *cachedPathGeneration) seedCanonical(orig, resolved tspath.RootedPath) {
	if resolved != "" && resolved != orig {
		cloned := cloneRootedPath(resolved)
		g.cache.LoadOrStore(cloned, cloned)
	}
}

type verifiedDirKey struct {
	origDir tspath.RootedPath
	realDir tspath.RootedPath
}

type cachedMetadataGeneration struct {
	vfs          *cachedvfs.FS
	stats        collections.SyncMap[tspath.RootedPath, vfs.FileInfo]
	entries      sync.Map // tspath.RootedDirectoryPath -> AccessibleDirectoryEntries or *sync.WaitGroup
	verifiedDirs sync.Map // verifiedDirKey -> bool
}

func (g *cachedMetadataGeneration) stat(base vfs.FS, path tspath.RootedPath) vfs.FileInfo {
	if info, ok := g.stats.Load(path); ok {
		return info
	}
	info := base.Stat(path)
	actual, _ := g.stats.LoadOrStore(path, info)
	return actual
}

func (g *cachedMetadataGeneration) loadCompletedEntries(path tspath.RootedDirectoryPath) (AccessibleDirectoryEntries, bool) {
	if entry, ok := g.entries.Load(path); ok {
		if cached, ok := entry.(AccessibleDirectoryEntries); ok {
			return cached, true
		}
	}
	return AccessibleDirectoryEntries{}, false
}

func (g *cachedMetadataGeneration) loadCachedEntries(realDir, dir tspath.RootedPath) (AccessibleDirectoryEntries, bool) {
	if isUsableRealDir(realDir) {
		if entries, ok := g.loadCompletedEntries(tspath.RootedDirectoryPathFromPath(realDir)); ok {
			return entries, true
		}
	}
	if dir != realDir {
		return g.loadCompletedEntries(tspath.RootedDirectoryPathFromPath(dir))
	}
	return AccessibleDirectoryEntries{}, false
}

func (g *cachedMetadataGeneration) loadCachedEntriesForParent(
	paths *cachedPathGeneration,
	dir tspath.RootedPath,
) (AccessibleDirectoryEntries, bool) {
	if entries, ok := g.loadCompletedEntries(tspath.RootedDirectoryPathFromPath(dir)); ok {
		return entries, true
	}
	if realDir, ok := paths.loadCompleted(dir); ok && realDir != dir && isUsableRealDir(realDir) {
		return g.loadCompletedEntries(tspath.RootedDirectoryPathFromPath(realDir))
	}
	return AccessibleDirectoryEntries{}, false
}

func (g *cachedMetadataGeneration) fastPathVerifiedDir(origDir, realDir tspath.RootedPath) (verified, known bool) {
	if !isUsableRealDir(realDir) {
		return false, true
	}
	if os.PathSeparator != '/' {
		return true, true
	}
	if v, ok := g.verifiedDirs.Load(verifiedDirKey{origDir: origDir, realDir: realDir}); ok {
		return v.(bool), true //nolint:forcetypeassert // verifiedDirs stores only bool outcomes.
	}
	return false, false
}

func (g *cachedMetadataGeneration) verifyRealDir(origDir, realDir tspath.RootedPath) bool {
	if verified, known := g.fastPathVerifiedDir(origDir, realDir); known {
		return verified
	}
	verified := probeUnixRealDir(origDir.AsString(), realDir.AsString())
	key := verifiedDirKey{
		origDir: cloneRootedPath(origDir),
		realDir: cloneRootedPath(realDir),
	}
	actual, _ := g.verifiedDirs.LoadOrStore(key, verified)
	return actual.(bool) //nolint:forcetypeassert // verifiedDirs stores only bool outcomes.
}

// probeUnixRealDir verifies two POSIX properties once per (origDir, realDir):
//  1. realDir is searchable (+x) via os.Lstat(realDir + "/.") without
//     filepath.Join stripping the trailing ".". Readable-only (0400)
//     directories allow os.ReadDir yet fail child lstat/EvalSymlinks with
//     EACCES.
//  2. When realDir != origDir, realDir refers to the same directory inode as
//     origDir (os.SameFile). On Unix, osvfs.Realpath normalizes literal
//     backslashes in symlink targets (e.g. a\b -> a/b); checking inode
//     identity prevents inspecting an unrelated a/b directory.
func probeUnixRealDir(origDir, realDir string) bool {
	if origDir == "" || realDir == "" ||
		strings.IndexByte(origDir, '\\') >= 0 ||
		strings.IndexByte(realDir, '\\') >= 0 {
		return false
	}
	probe := realDir
	if !strings.HasSuffix(probe, "/") {
		probe += "/"
	}
	probe += "."
	dotInfo, err := os.Lstat(probe)
	if err != nil || !dotInfo.IsDir() {
		return false
	}
	if realDir == origDir {
		return true
	}
	origInfo, err := os.Stat(origDir)
	if err != nil {
		return false
	}
	return os.SameFile(origInfo, dotInfo)
}

// Keep path and metadata entries separate. Chtimes can then release the old
// metadata without changing the real paths used to resolve overlay buffers.
// An in-flight lookup can only populate its original cache.
//
// hierarchicalRealpath may only be enabled when FS delegates Realpath and
// GetAccessibleEntries directly to osvfs.FS() (where GetAccessibleEntries
// returns sorted Files/Directories and an accurate non-nil Symlinks set from
// os.ReadDir).
type cachedBOMSourceFS struct {
	vfs.FS
	unifyStat            bool
	hierarchicalRealpath bool
	metadata             atomic.Pointer[cachedMetadataGeneration]
	paths                atomic.Pointer[cachedPathGeneration]
}

var (
	_ vfs.FS                             = (*cachedBOMSourceFS)(nil)
	_ utils.BOMSource                    = (*cachedBOMSourceFS)(nil)
	_ AccessibleDirectoryEntriesFS       = (*cachedBOMSourceFS)(nil)
	_ CachedAccessibleDirectoryEntriesFS = (*cachedBOMSourceFS)(nil)
	_ overlayProbeFS                     = (*cachedBOMSourceFS)(nil)
)

func (f *cachedBOMSourceFS) NextSourceFS() vfs.FS {
	return CachedFS(NextSourceFS(f.FS))
}

func (f *cachedBOMSourceFS) InvalidateSourceFS(timestampsOnly bool) {
	InvalidateSourceFS(f.FS, timestampsOnly)
	f.reset(timestampsOnly)
}

func (f *cachedBOMSourceFS) HasCachedMetadata() bool { return true }

func (f *cachedBOMSourceFS) probeOverlay(depth int, state *overlayProbeState) bool {
	if f == nil {
		return false
	}
	return probeOverlay(f.FS, depth+1, state)
}

func (f *cachedBOMSourceFS) reset(timestampsOnly bool) {
	gen := &cachedMetadataGeneration{}
	if !f.unifyStat {
		gen.vfs = cachedvfs.From(f.FS)
	}
	// Publish metadata before paths so any Realpath observing a new path
	// generation is guaranteed to observe the matching (or newer) metadata
	// generation and never pairs new paths with pre-invalidation entries.
	f.metadata.Store(gen)
	if !timestampsOnly {
		f.paths.Store(&cachedPathGeneration{})
	}
}

func (f *cachedBOMSourceFS) ReadSourceBOM(path string) (bool, error) {
	return utils.ReadSourceBOM(f.FS, path)
}

func (f *cachedBOMSourceFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	paths := f.paths.Load()
	if !f.hierarchicalRealpath {
		return paths.query(path, f.FS.Realpath)
	}
	if resolved, ok := paths.loadCompleted(path); ok {
		return resolved
	}
	meta := f.metadata.Load()
	return f.resolveHierarchicalRealpath(paths, meta, path, true)
}

func (f *cachedBOMSourceFS) resolveHierarchicalRealpath(
	paths *cachedPathGeneration,
	meta *cachedMetadataGeneration,
	path tspath.RootedPath,
	populateEntries bool,
) tspath.RootedPath {
	if resolved, ok := paths.loadCompleted(path); ok {
		return resolved
	}
	dir, base, ok := splitHierarchicalRealpath(path.AsString())
	if !ok {
		return paths.query(path, f.FS.Realpath)
	}

	// Lock-free in-memory fast path when the parent directory's realpath,
	// searchability/identity verification, and directory entries are already
	// cached. Avoids allocating a single-flight WaitGroup for sibling leaves.
	if realDir, dirOK := paths.loadCompleted(dir); dirOK {
		verified, known := meta.fastPathVerifiedDir(dir, realDir)
		if known && !verified {
			return paths.query(path, f.FS.Realpath)
		}
		if known && verified {
			if entries, entriesOK := meta.loadCachedEntries(realDir, dir); entriesOK {
				if resolved, matched := matchNonSymlinkEntry(realDir, dir, path, base, entries); matched {
					if resolved == path {
						cloned := cloneRootedPath(path)
						paths.cache.LoadOrStore(cloned, cloned)
						return cloned
					}
					paths.cache.LoadOrStore(cloneRootedPath(path), resolved)
					return resolved
				}
				return paths.query(path, f.FS.Realpath)
			}
		}
	}

	return paths.query(path, func(clonedPath tspath.RootedPath) tspath.RootedPath {
		cDir, cBase, _ := splitHierarchicalRealpath(clonedPath.AsString())
		if !populateEntries {
			// Ancestor directory resolution climbs only across parents whose
			// entries are already cached, stopping cleanly at the boundary of
			// walked trees instead of listing /, home, temp, or node_modules.
			parentEntries, hasParent := meta.loadCachedEntriesForParent(paths, cDir)
			if !hasParent || !isExactNonSymlinkEntry(cBase, parentEntries) {
				resolved := f.FS.Realpath(clonedPath)
				if meta.verifyRealDir(clonedPath, resolved) {
					paths.seedCanonical(clonedPath, resolved)
				}
				return resolved
			}
			realParent := f.resolveHierarchicalRealpath(paths, meta, cDir, false)
			if meta.verifyRealDir(cDir, realParent) {
				if resolved, matched := joinVerifiedChild(realParent, cDir, clonedPath, cBase); matched {
					if meta.verifyRealDir(clonedPath, resolved) {
						paths.seedCanonical(clonedPath, resolved)
					}
					return resolved
				}
			}
			resolved := f.FS.Realpath(clonedPath)
			if meta.verifyRealDir(clonedPath, resolved) {
				paths.seedCanonical(clonedPath, resolved)
			}
			return resolved
		}

		realDir := f.resolveHierarchicalRealpath(paths, meta, cDir, false)
		if !meta.verifyRealDir(cDir, realDir) {
			return f.FS.Realpath(clonedPath)
		}
		entries, hasCached := meta.loadCachedEntries(realDir, cDir)
		if !hasCached {
			entries = f.getEntriesInGen(meta, tspath.RootedDirectoryPathFromPath(realDir))
		}
		if resolved, matched := matchNonSymlinkEntry(realDir, cDir, clonedPath, cBase, entries); matched {
			return resolved
		}
		return f.FS.Realpath(clonedPath)
	})
}

func isNetworkPath(path string) bool {
	if len(path) < 2 || (path[0] != '/' && path[0] != '\\') {
		return false
	}
	if path[1] == '/' || path[1] == '\\' {
		return true
	}
	return len(path) >= 3 && path[1] == '?' && path[2] == '?' && (len(path) == 3 || path[3] == '/' || path[3] == '\\')
}

func isUsableRealDir(realDir tspath.RootedPath) bool {
	s := realDir.AsString()
	if s == "" || isNetworkPath(s) {
		return false
	}
	return os.PathSeparator != '/' || strings.IndexByte(s, '\\') < 0
}

func isHierarchicalBaseCandidate(base string) bool {
	if base == "" || base == "." || base == ".." {
		return false
	}
	if runtime.GOOS == "windows" {
		if last := base[len(base)-1]; last == '.' || last == ' ' {
			return false
		}
	}
	for i := range len(base) {
		b := base[i]
		if b >= 0x80 {
			return false
		}
		if runtime.GOOS == "windows" && b == '~' {
			return false
		}
	}
	return true
}

func splitHierarchicalRealpath(raw string) (dir tspath.RootedPath, base string, ok bool) {
	if len(raw) < 2 || len(raw) >= hierarchicalRealpathMaxBytes() || isNetworkPath(raw) {
		return "", "", false
	}
	if os.PathSeparator == '/' && strings.IndexByte(raw, '\\') >= 0 {
		return "", "", false
	}
	var rootLen int
	if raw[0] == '/' {
		rootLen = 1
	} else if len(raw) > 3 && tspath.IsVolumeCharacter(raw[0]) && raw[1] == ':' && raw[2] == '/' {
		rootLen = 3
	} else {
		return "", "", false
	}
	if len(raw) <= rootLen {
		return "", "", false
	}
	if _, normalized := tspath.TryRootedPathFromNormalized(raw); !normalized {
		return "", "", false
	}
	lastSlash := strings.LastIndexByte(raw, '/')
	if lastSlash < rootLen {
		dir = tspath.RootedPath(raw[:rootLen])
		base = raw[rootLen:]
	} else {
		dir = tspath.RootedPath(raw[:lastSlash])
		base = raw[lastSlash+1:]
	}
	if !isHierarchicalBaseCandidate(base) {
		return "", "", false
	}
	return dir, base, true
}

func isExactNonSymlinkEntry(base string, entries AccessibleDirectoryEntries) bool {
	if entries.Symlinks == nil {
		return false
	}
	if _, isSymlink := entries.Symlinks[base]; isSymlink {
		return false
	}
	if _, found := slices.BinarySearch(entries.Files, base); found {
		return true
	}
	_, found := slices.BinarySearch(entries.Directories, base)
	return found
}

// hierarchicalRealpathMaxBytes returns the platform path length limit (including
// NUL) at or above which joining realDir + "/" + base must decline the shortcut
// and fall back to f.FS.Realpath. Otherwise expanding a short readable symlink
// alias past PATH_MAX / MAX_PATH can turn a readable alias into ENAMETOOLONG
// whereas osvfs.Realpath fails EvalSymlinks and preserves the readable alias.
func hierarchicalRealpathMaxBytes() int {
	switch runtime.GOOS {
	case "darwin", "freebsd", "netbsd", "openbsd", "dragonfly":
		return 1024
	case "linux":
		return 4096
	case "windows":
		return 260
	default:
		return 1024
	}
}

func joinVerifiedChild(realDir, origDir, origPath tspath.RootedPath, base string) (tspath.RootedPath, bool) {
	if !isUsableRealDir(realDir) {
		return "", false
	}
	maxBytes := hierarchicalRealpathMaxBytes()
	if len(origPath) >= maxBytes {
		return "", false
	}
	if realDir == origDir {
		return origPath, true
	}
	realStr := realDir.AsString()
	sepLen := 1
	if realStr[len(realStr)-1] == '/' {
		sepLen = 0
	}
	if len(realStr)+sepLen+len(base) >= maxBytes {
		return "", false
	}
	if sepLen == 0 {
		return tspath.RootedPath(realStr + base), true
	}
	return tspath.RootedPath(realStr + "/" + base), true
}

func matchNonSymlinkEntry(
	realDir, origDir, origPath tspath.RootedPath,
	base string,
	entries AccessibleDirectoryEntries,
) (tspath.RootedPath, bool) {
	if !isExactNonSymlinkEntry(base, entries) {
		return "", false
	}
	return joinVerifiedChild(realDir, origDir, origPath, base)
}

func (f *cachedBOMSourceFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	gen := f.metadata.Load()
	if f.unifyStat {
		return gen.stat(f.FS, path)
	}
	return gen.vfs.Stat(path)
}

func (f *cachedBOMSourceFS) FileExists(path tspath.RootedFilePath) bool {
	gen := f.metadata.Load()
	if f.unifyStat {
		info := gen.stat(f.FS, path.AsPath())
		return info != nil && !info.IsDir()
	}
	return gen.vfs.FileExists(path)
}

func (f *cachedBOMSourceFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	gen := f.metadata.Load()
	if f.unifyStat {
		info := gen.stat(f.FS, path.AsPath())
		return info != nil && info.IsDir()
	}
	return gen.vfs.DirectoryExists(path)
}

func (f *cachedBOMSourceFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	return f.GetAccessibleEntriesWithCompleteness(path).Entries
}

func (f *cachedBOMSourceFS) getEntriesInGen(gen *cachedMetadataGeneration, path tspath.RootedDirectoryPath) AccessibleDirectoryEntries {
	return singleFlightQuery(
		&gen.entries,
		path,
		cloneRootedDirectoryPath,
		func(p tspath.RootedDirectoryPath) AccessibleDirectoryEntries {
			return getAccessibleEntriesComplete(f.FS, p)
		},
	)
}

func (f *cachedBOMSourceFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) AccessibleDirectoryEntries {
	if f == nil {
		return AccessibleDirectoryEntries{}
	}
	return f.getEntriesInGen(f.metadata.Load(), path)
}

func (f *cachedBOMSourceFS) CachedAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath, _ CachedDirectoryEntriesProbe) (AccessibleDirectoryEntries, bool) {
	if f == nil {
		return AccessibleDirectoryEntries{}, false
	}
	return f.metadata.Load().loadCompletedEntries(path)
}

func (f *cachedBOMSourceFS) WriteFile(path tspath.RootedFilePath, data string) error {
	defer f.reset(false)
	return f.FS.WriteFile(path, data)
}

func (f *cachedBOMSourceFS) AppendFile(path tspath.RootedFilePath, data string) error {
	defer f.reset(false)
	return f.FS.AppendFile(path, data)
}

func (f *cachedBOMSourceFS) Remove(path tspath.RootedPath) error {
	defer f.reset(false)
	return f.FS.Remove(path)
}

func (f *cachedBOMSourceFS) Chtimes(path tspath.RootedPath, atime, mtime time.Time) error {
	defer f.reset(true)
	return f.FS.Chtimes(path, atime, mtime)
}

type bundledBOMSourceFS struct {
	vfs.FS
	base vfs.FS
}

var (
	_ vfs.FS                             = (*bundledBOMSourceFS)(nil)
	_ utils.BOMSource                    = (*bundledBOMSourceFS)(nil)
	_ AccessibleDirectoryEntriesFS       = (*bundledBOMSourceFS)(nil)
	_ CachedAccessibleDirectoryEntriesFS = (*bundledBOMSourceFS)(nil)
	_ overlayProbeFS                     = (*bundledBOMSourceFS)(nil)
)

func (f *bundledBOMSourceFS) NextSourceFS() vfs.FS {
	return BundledFS(NextSourceFS(f.base))
}

func (f *bundledBOMSourceFS) InvalidateSourceFS(timestampsOnly bool) {
	InvalidateSourceFS(f.base, timestampsOnly)
}

func (f *bundledBOMSourceFS) HasCachedMetadata() bool {
	return HasCachedMetadata(f.base)
}

func (f *bundledBOMSourceFS) probeOverlay(depth int, state *overlayProbeState) bool {
	if f == nil {
		return false
	}
	return probeOverlay(f.base, depth+1, state)
}

func (f *bundledBOMSourceFS) ReadSourceBOM(path string) (bool, error) {
	if bundled.IsBundled(path) {
		return false, nil
	}
	return utils.ReadSourceBOM(f.base, path)
}

func (f *bundledBOMSourceFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) AccessibleDirectoryEntries {
	if f == nil {
		return AccessibleDirectoryEntries{}
	}
	if bundled.IsBundled(path.AsString()) {
		entries := f.GetAccessibleEntries(path)
		return AccessibleDirectoryEntries{
			Entries:  entries,
			Complete: hasDirectoryEntries(entries),
		}
	}
	return getAccessibleEntriesComplete(f.base, path)
}

func (f *bundledBOMSourceFS) CachedAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath, probe CachedDirectoryEntriesProbe) (AccessibleDirectoryEntries, bool) {
	if f == nil || bundled.IsBundled(path.AsString()) {
		return AccessibleDirectoryEntries{}, false
	}
	return probe.Lookup(f.base, path)
}
