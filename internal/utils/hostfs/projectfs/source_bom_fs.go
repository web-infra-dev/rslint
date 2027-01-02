package projectfs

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
	"github.com/microsoft/TypeScript/tsc/shim/nativepath"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/singleflight"
	"github.com/web-infra-dev/rslint/internal/utils/sourcebom"
	"github.com/zeebo/xxh3"
	"golang.org/x/sys/cpu"
)

// diskReadSemaphore bounds concurrent raw disk reads to match osvfs's read
// semaphore (128), preventing file descriptor exhaustion during parallel
// Program loading.
var diskReadSemaphore = make(chan struct{}, 128)

// NewDiskFSWithBOM returns a fresh OS-backed [vfs.FS] that captures each file's
// byte order mark during ReadFile and implements [sourcebom.BOMSource]. Recorded BOM
// observations live only for the returned instance's lifetime; create a fresh
// instance per lint run or request so state stays bounded and never leaks
// across unrelated disk generations.
func NewDiskFSWithBOM() vfs.FS {
	return newBOMTrackingDiskFS(osvfs.FS(), nil)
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

// BundledFS wraps base with [bundled.WrapFS] while preserving [sourcebom.BOMSource].
// Embedded bundled library paths report no BOM without consulting disk or base.
func BundledFS(base vfs.FS) vfs.FS {
	if existing, ok := base.(*bundledBOMSourceFS); ok && existing != nil {
		return existing
	}
	return &bundledBOMSourceFS{
		FS:   bundled.WrapFS(base),
		base: base,
	}
}

// NewCachedDiskFS returns a fresh bundled, metadata-cached OS filesystem that
// captures byte order marks on ReadFile and preserves [sourcebom.BOMSource] across every
// wrapper layer.
func NewCachedDiskFS() vfs.FS {
	return BundledFS(CachedFS(NewDiskFSWithBOM()))
}

// ReadDiskFileWithBOM reads an OS disk file once, decodes its text with the
// same UTF-8/UTF-16 handling as [NewDiskFSWithBOM], and preserves a leading
// encoding byte order mark in the returned string without allocating a tracking
// filesystem.
func ReadDiskFileWithBOM(path string) (string, bool) {
	if nativepath.IsNetworkPath(path) {
		return "", false
	}
	normalized, rootName, rest, _ := splitDiskPath(path)
	if nativepath.IsNetworkPath(normalized) {
		return "", false
	}
	b, err := readDiskFileBytes(rootName, rest)
	if err != nil {
		return "", false
	}
	contents, hasBOM := decodeSourceBytes(b)
	if hasBOM {
		return sourcebom.BOM + contents, true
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
	_ vfs.FS                                      = (*bomTrackingDiskFS)(nil)
	_ sourcebom.BOMSource                         = (*bomTrackingDiskFS)(nil)
	_ hostfs.AccessibleDirectoryEntriesFS         = (*bomTrackingDiskFS)(nil)
	_ hostfs.DirectoryEntriesCompletenessProvider = (*bomTrackingDiskFS)(nil)
	_ hostfs.OverlayProbeFS                       = (*bomTrackingDiskFS)(nil)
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
	raw := path.AsString()
	if nativepath.IsNetworkPath(raw) {
		return "", false
	}
	normalized, rootName, rest, rootLen := splitDiskPath(raw)
	if nativepath.IsNetworkPath(normalized) {
		return "", false
	}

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
	return sourcebom.ReadSourceBOM(f.FS, path)
}

func (f *bomTrackingDiskFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) hostfs.AccessibleDirectoryEntries {
	if f == nil {
		return hostfs.AccessibleDirectoryEntries{}
	}
	return hostfs.GetAccessibleEntriesWithCompleteness(f.FS, path)
}

func (f *bomTrackingDiskFS) DirectoryEntriesCompletenessBase(_ tspath.RootedDirectoryPath) (vfs.FS, bool) {
	if f == nil {
		return f, true
	}
	return f.FS, true
}

func (f *bomTrackingDiskFS) ProbeOverlay(probe hostfs.OverlayProbe) bool {
	if f == nil {
		return false
	}
	return probe.Has(f.FS)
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
	p := hostfs.NormalizeAbsoluteDrive(normalized)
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
	p := hostfs.ExactPathID(path)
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
// and sourcebom.readBOMHeader so ReadFile and BOM tracking stay in exact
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

type cachedPathGeneration struct {
	cache sync.Map // tspath.RootedPath -> tspath.RootedPath or pending single-flight entry
}

func (g *cachedPathGeneration) loadCompleted(path tspath.RootedPath) (tspath.RootedPath, bool) {
	if g == nil {
		return "", false
	}
	if entry, ok := g.cache.Load(path); ok {
		if resolved, ok := entry.(tspath.RootedPath); ok {
			return resolved, true
		}
	}
	return "", false
}

func (g *cachedPathGeneration) query(path tspath.RootedPath, fn func(tspath.RootedPath) tspath.RootedPath) tspath.RootedPath {
	if g == nil {
		if fn == nil {
			return path
		}
		return fn(path)
	}
	return singleflight.Query(&g.cache, path, hostfs.CloneRootedPath, fn)
}

type cachedMetadataGeneration struct {
	vfs     *cachedvfs.FS
	stats   collections.SyncMap[tspath.RootedPath, vfs.FileInfo]
	entries sync.Map // tspath.RootedDirectoryPath -> hostfs.AccessibleDirectoryEntries or pending single-flight entry
}

func (g *cachedMetadataGeneration) stat(base vfs.FS, path tspath.RootedPath) vfs.FileInfo {
	if base == nil {
		return nil
	}
	if g == nil {
		return base.Stat(path)
	}
	if info, ok := g.stats.Load(path); ok {
		return info
	}
	info := base.Stat(path)
	actual, _ := g.stats.LoadOrStore(hostfs.CloneRootedPath(path), info)
	return actual
}

func (g *cachedMetadataGeneration) loadCompletedEntries(path tspath.RootedDirectoryPath) (hostfs.AccessibleDirectoryEntries, bool) {
	if g == nil {
		return hostfs.AccessibleDirectoryEntries{}, false
	}
	if entry, ok := g.entries.Load(path); ok {
		if cached, ok := entry.(hostfs.AccessibleDirectoryEntries); ok {
			return cached, true
		}
	}
	return hostfs.AccessibleDirectoryEntries{}, false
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
	_ vfs.FS                                      = (*cachedBOMSourceFS)(nil)
	_ sourcebom.BOMSource                         = (*cachedBOMSourceFS)(nil)
	_ hostfs.AccessibleDirectoryEntriesFS         = (*cachedBOMSourceFS)(nil)
	_ hostfs.CachedAccessibleDirectoryEntriesFS   = (*cachedBOMSourceFS)(nil)
	_ hostfs.DirectoryEntriesCompletenessProvider = (*cachedBOMSourceFS)(nil)
	_ hostfs.OverlayProbeFS                       = (*cachedBOMSourceFS)(nil)
)

func (f *cachedBOMSourceFS) NextSourceFS() vfs.FS {
	return CachedFS(hostfs.NextSourceFS(f.FS))
}

func (f *cachedBOMSourceFS) InvalidateSourceFS(timestampsOnly bool) {
	hostfs.InvalidateSourceFS(f.FS, timestampsOnly)
	f.reset(timestampsOnly)
}

func (f *cachedBOMSourceFS) HasCachedMetadata() bool { return true }

func (f *cachedBOMSourceFS) DirectoryEntriesCompletenessBase(_ tspath.RootedDirectoryPath) (vfs.FS, bool) {
	if f == nil {
		return f, true
	}
	return f.FS, true
}

func (f *cachedBOMSourceFS) ProbeOverlay(probe hostfs.OverlayProbe) bool {
	if f == nil {
		return false
	}
	return probe.Has(f.FS)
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
	if f == nil || f.FS == nil {
		return false, nil
	}
	return sourcebom.ReadSourceBOM(f.FS, path)
}

func (f *cachedBOMSourceFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	if f == nil || f.FS == nil {
		return path
	}
	paths := f.paths.Load()
	if !f.hierarchicalRealpath {
		return paths.query(path, f.FS.Realpath)
	}
	if resolved, ok := paths.loadCompleted(path); ok {
		return resolved
	}
	meta := f.metadata.Load()
	return f.resolveHierarchicalRealpath(paths, meta, path)
}

// resolveHierarchicalRealpath fast-paths exact-case non-symlink children inside
// canonical parent directories (realDir == dir) using only already-cached
// directory listings. Because the shortcut is strictly passive (never calling
// GetAccessibleEntries on unlisted directories) and never rewrites path to a
// different string, returning path is mathematically identical to
// osvfs.FS().Realpath(path) on both OS success and any OS error (EACCES, ACL
// attribute denial, 0400 parent, ENAMETOOLONG), while never triggering ReadDir
// or symlink Stat scans on unlisted directories such as node_modules.
func (f *cachedBOMSourceFS) resolveHierarchicalRealpath(
	paths *cachedPathGeneration,
	meta *cachedMetadataGeneration,
	path tspath.RootedPath,
) tspath.RootedPath {
	dir, base, ok := splitHierarchicalRealpath(path.AsString())
	if !ok {
		return paths.query(path, f.FS.Realpath)
	}

	entries, hasEntries := meta.loadCompletedEntries(tspath.RootedDirectoryPathFromPath(dir))
	if !hasEntries || !entries.Complete || !isExactNonSymlinkEntry(base, entries) {
		return paths.query(path, f.FS.Realpath)
	}

	// Lock-free in-memory fast path when dir's realpath is already cached.
	if realDir, dirOK := paths.loadCompleted(dir); dirOK {
		if realDir == dir {
			cloned := hostfs.CloneRootedPath(path)
			paths.cache.LoadOrStore(cloned, cloned)
			return cloned
		}
		return paths.query(path, f.FS.Realpath)
	}

	return paths.query(path, func(clonedPath tspath.RootedPath) tspath.RootedPath {
		cDir, _, _ := splitHierarchicalRealpath(clonedPath.AsString())
		if f.resolveCanonicalDir(paths, meta, cDir) == cDir {
			return clonedPath
		}
		return f.FS.Realpath(clonedPath)
	})
}

// resolveCanonicalDir resolves an ancestor directory, climbing only across
// parents whose directory listings are already cached and confirmed canonical.
func (f *cachedBOMSourceFS) resolveCanonicalDir(
	paths *cachedPathGeneration,
	meta *cachedMetadataGeneration,
	dir tspath.RootedPath,
) tspath.RootedPath {
	if resolved, ok := paths.loadCompleted(dir); ok {
		return resolved
	}
	parent, base, ok := splitHierarchicalRealpath(dir.AsString())
	if !ok {
		return paths.query(dir, f.FS.Realpath)
	}
	if realParent, parentOK := paths.loadCompleted(parent); parentOK {
		if realParent == parent {
			if parentEntries, hasParent := meta.loadCompletedEntries(tspath.RootedDirectoryPathFromPath(parent)); hasParent {
				if parentEntries.Complete && isExactNonSymlinkEntry(base, parentEntries) {
					cloned := hostfs.CloneRootedPath(dir)
					paths.cache.LoadOrStore(cloned, cloned)
					return cloned
				}
			}
		}
		return paths.query(dir, f.FS.Realpath)
	}
	return paths.query(dir, func(clonedDir tspath.RootedPath) tspath.RootedPath {
		cParent, cBase, _ := splitHierarchicalRealpath(clonedDir.AsString())
		parentEntries, hasParent := meta.loadCompletedEntries(tspath.RootedDirectoryPathFromPath(cParent))
		if !hasParent || !parentEntries.Complete || !isExactNonSymlinkEntry(cBase, parentEntries) {
			return f.FS.Realpath(clonedDir)
		}
		if f.resolveCanonicalDir(paths, meta, cParent) == cParent {
			return clonedDir
		}
		return f.FS.Realpath(clonedDir)
	})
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
	if len(raw) < 2 || nativepath.IsNetworkPath(raw) {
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

func isExactNonSymlinkEntry(base string, entries hostfs.AccessibleDirectoryEntries) bool {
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

func (f *cachedBOMSourceFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	if f == nil || f.FS == nil {
		return nil
	}
	gen := f.metadata.Load()
	if f.unifyStat {
		return gen.stat(f.FS, path)
	}
	if gen == nil || gen.vfs == nil {
		return f.FS.Stat(path)
	}
	return gen.vfs.Stat(path)
}

func (f *cachedBOMSourceFS) FileExists(path tspath.RootedFilePath) bool {
	if f == nil || f.FS == nil {
		return false
	}
	gen := f.metadata.Load()
	if f.unifyStat {
		info := gen.stat(f.FS, path.AsPath())
		return info != nil && !info.IsDir()
	}
	if gen == nil || gen.vfs == nil {
		return f.FS.FileExists(path)
	}
	return gen.vfs.FileExists(path)
}

func (f *cachedBOMSourceFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	if f == nil || f.FS == nil {
		return false
	}
	gen := f.metadata.Load()
	if f.unifyStat {
		info := gen.stat(f.FS, path.AsPath())
		return info != nil && info.IsDir()
	}
	if gen == nil || gen.vfs == nil {
		return f.FS.DirectoryExists(path)
	}
	return gen.vfs.DirectoryExists(path)
}

func (f *cachedBOMSourceFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	return f.GetAccessibleEntriesWithCompleteness(path).Entries
}

func (f *cachedBOMSourceFS) getEntriesInGen(gen *cachedMetadataGeneration, path tspath.RootedDirectoryPath) hostfs.AccessibleDirectoryEntries {
	if gen == nil {
		return hostfs.GetAccessibleEntriesWithCompleteness(f.FS, path)
	}
	return singleflight.Query(
		&gen.entries,
		path,
		hostfs.CloneRootedDirectoryPath,
		func(p tspath.RootedDirectoryPath) hostfs.AccessibleDirectoryEntries {
			return hostfs.GetAccessibleEntriesWithCompleteness(f.FS, p)
		},
	)
}

func (f *cachedBOMSourceFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) hostfs.AccessibleDirectoryEntries {
	if f == nil {
		return hostfs.AccessibleDirectoryEntries{}
	}
	return f.getEntriesInGen(f.metadata.Load(), path)
}

func (f *cachedBOMSourceFS) CachedAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath, _ hostfs.CachedDirectoryEntriesProbe) (hostfs.AccessibleDirectoryEntries, bool) {
	if f == nil {
		return hostfs.AccessibleDirectoryEntries{}, false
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
	_ vfs.FS                                      = (*bundledBOMSourceFS)(nil)
	_ sourcebom.BOMSource                         = (*bundledBOMSourceFS)(nil)
	_ hostfs.AccessibleDirectoryEntriesFS         = (*bundledBOMSourceFS)(nil)
	_ hostfs.CachedAccessibleDirectoryEntriesFS   = (*bundledBOMSourceFS)(nil)
	_ hostfs.CachedDirectoryEntriesForwarder      = (*bundledBOMSourceFS)(nil)
	_ hostfs.DirectoryEntriesCompletenessProvider = (*bundledBOMSourceFS)(nil)
	_ hostfs.OverlayProbeFS                       = (*bundledBOMSourceFS)(nil)
)

func (f *bundledBOMSourceFS) NextSourceFS() vfs.FS {
	return BundledFS(hostfs.NextSourceFS(f.base))
}

func (f *bundledBOMSourceFS) InvalidateSourceFS(timestampsOnly bool) {
	hostfs.InvalidateSourceFS(f.base, timestampsOnly)
}

func (f *bundledBOMSourceFS) HasCachedMetadata() bool {
	return hostfs.HasCachedMetadata(f.base)
}

func (f *bundledBOMSourceFS) CachedDirectoryEntriesTarget() vfs.FS {
	if f == nil {
		return nil
	}
	return f.base
}

func (f *bundledBOMSourceFS) DirectoryEntriesCompletenessBase(path tspath.RootedDirectoryPath) (vfs.FS, bool) {
	if f == nil {
		return f, true
	}
	if bundled.IsBundled(path.AsString()) {
		return nil, false
	}
	return f.base, true
}

func (f *bundledBOMSourceFS) ProbeOverlay(probe hostfs.OverlayProbe) bool {
	if f == nil {
		return false
	}
	return probe.Has(f.base)
}

func (f *bundledBOMSourceFS) ReadSourceBOM(path string) (bool, error) {
	if f == nil {
		return false, nil
	}
	if bundled.IsBundled(path) {
		return false, nil
	}
	if f.base == nil {
		return false, nil
	}
	return sourcebom.ReadSourceBOM(f.base, path)
}

func (f *bundledBOMSourceFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) hostfs.AccessibleDirectoryEntries {
	if f == nil {
		return hostfs.AccessibleDirectoryEntries{}
	}
	if bundled.IsBundled(path.AsString()) {
		if f.FS == nil {
			return hostfs.AccessibleDirectoryEntries{}
		}
		entries := f.GetAccessibleEntries(path)
		return hostfs.AccessibleDirectoryEntries{
			Entries:  entries,
			Complete: len(entries.Files) > 0 || len(entries.Directories) > 0,
		}
	}
	return hostfs.GetAccessibleEntriesWithCompleteness(f.base, path)
}

func (f *bundledBOMSourceFS) CachedAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath, probe hostfs.CachedDirectoryEntriesProbe) (hostfs.AccessibleDirectoryEntries, bool) {
	if f == nil || bundled.IsBundled(path.AsString()) {
		return hostfs.AccessibleDirectoryEntries{}, false
	}
	return probe.Lookup(f.base, path)
}
