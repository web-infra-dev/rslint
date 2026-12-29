package loader

import (
	"errors"
	"fmt"
	"hash/maphash"
	"strings"
	"sync"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// WithFrozenIO keeps Program filenames in their authored path space while
// directing filesystem operations through the identities captured by planning.
// Apply it before NewSession, and put each fix generation's memory overlay
// above the returned view. Unknown paths retain their current coordinates.
func WithFrozenIO(baseFS vfs.FS, pathSpaces *config.PathSpaceSnapshot, files []target.File) (vfs.FS, error) {
	if isNilFS(baseFS) {
		return nil, errors.New("program loader: frozen IO requires a filesystem")
	}
	directories := pathSpaces.DirectoryIdentities()
	caseSensitive := baseFS.CaseSensitivity().IsCaseSensitive()

	if canUseIdentityFastPath(caseSensitive, directories, files) {
		view := &frozenIdentityFS{
			FS: baseFS,
		}
		if len(files) > 0 {
			frozenFiles := make(map[string]struct{}, len(files))
			for _, file := range files {
				if file.CanonicalPath != "" {
					frozenFiles[tspath.NormalizePath(file.CanonicalPath)] = struct{}{}
				}
			}
			if len(frozenFiles) > 0 {
				view.files = frozenFiles
			}
		}
		if len(directories) > 0 || len(files) > 0 {
			identityDirs := make(map[string]struct{}, len(directories))
			for _, directory := range directories {
				identityDirs[directory.LexicalPath] = struct{}{}
			}
			for _, file := range files {
				if file.Path != "" && file.CanonicalPath != "" && file.CanonicalParentPath != "" {
					parent := tspath.GetDirectoryPath(tspath.NormalizePath(file.Path))
					identityDirs[parent] = struct{}{}
				}
			}
			if len(identityDirs) > 0 {
				view.identityDirs = identityDirs
			}
		}
		return view, nil
	}

	view := &frozenFileSystem{
		FS:      baseFS,
		parents: make(map[string]string, len(directories)),
		seed:    maphash.MakeSeed(),
		shards:  new([frozenPathShardCount]frozenPathShard),
	}
	if len(files) > 0 {
		view.files = make(map[string]string, len(files))
	}
	for _, directory := range directories {
		view.parents[config.ExactPathID(directory.LexicalPath)] = directory.CanonicalPath
	}
	// A canonical target path is already an identity, even if another input
	// happens to use that spelling as its lexical alias.
	for _, file := range files {
		if file.CanonicalPath != "" {
			canonical := tspath.NormalizePath(file.CanonicalPath)
			view.files[config.ExactPathID(canonical)] = canonical
		}
	}
	for _, file := range files {
		if file.Path == "" || file.CanonicalPath == "" {
			continue
		}
		path := tspath.NormalizePath(file.Path)
		canonical := tspath.NormalizePath(file.CanonicalPath)
		if path != canonical {
			id := config.ExactPathID(path)
			if _, exists := view.files[id]; !exists {
				view.files[id] = canonical
			}
		}
		if file.CanonicalParentPath != "" {
			parent := tspath.GetDirectoryPath(path)
			physicalParent := tspath.NormalizePath(file.CanonicalParentPath)
			parentID := config.ExactPathID(parent)
			if existing, ok := view.parents[parentID]; ok && config.ExactPathID(existing) != config.ExactPathID(physicalParent) {
				return nil, fmt.Errorf("program loader: conflicting frozen parent identities for %q", parent)
			}
			view.parents[parentID] = physicalParent
			if parent != physicalParent || (len(path) > tspath.GetRootLength(path) && tspath.HasTrailingDirectorySeparator(path)) {
				alias := joinPhysicalChild(physicalParent, tspath.GetBaseFileName(path))
				id := config.ExactPathID(alias)
				if _, exists := view.files[id]; !exists {
					view.files[id] = canonical
				}
			}
		}
	}
	view.pathLimit = frozenShardLimit(len(view.files), frozenShardPathLimit)
	view.dirLimit = frozenShardLimit(len(view.parents), frozenShardDirLimit)
	if !caseSensitive {
		view.keyPrefix = frozenKeyPrefix(view.files, view.parents)
		view.foldedKeyPrefix = tspath.CaseInsensitive.Canonicalize(view.keyPrefix)
		view.foldedFiles = foldedFrozenPaths(view.files, view.keyPrefix)
		view.foldedParents = foldedFrozenPaths(view.parents, view.keyPrefix)
	}
	return view, nil
}

func isExactPOSIXIdentity(path string) bool {
	return tspath.GetRootLength(path) == 1 &&
		(len(path) <= 1 || !tspath.HasTrailingDirectorySeparator(path)) &&
		tspath.NormalizePath(path) == path &&
		config.ExactPathID(path) == path
}

// canUseIdentityFastPath reports whether every planned directory and file
// identity maps exclusively to itself with exact byte equality, so ioPath and
// Realpath can bypass parent-map walking and the projection cache lock without
// changing any path spelling.
//
// An empty snapshot is always identity-only on any filesystem. For non-empty
// snapshots, case-insensitive filesystems still canonicalize differently-cased
// caller spellings against frozen directories and files (e.g. mixed-volume
// case-sensitive mounts), and ExactPathID folds Windows drive letters and
// non-disk roots even on case-sensitive filesystems; restrict non-empty fast
// paths to case-sensitive exact POSIX identities where no rewrite is possible.
func canUseIdentityFastPath(caseSensitive bool, directories []config.DirectoryIdentity, files []target.File) bool {
	if len(directories) == 0 && len(files) == 0 {
		return true
	}
	if !caseSensitive {
		return false
	}
	for _, directory := range directories {
		if directory.LexicalPath != directory.CanonicalPath || !isExactPOSIXIdentity(directory.LexicalPath) {
			return false
		}
	}
	for _, file := range files {
		if file.CanonicalPath == "" {
			continue
		}
		canonical := tspath.NormalizePath(file.CanonicalPath)
		if !isExactPOSIXIdentity(canonical) {
			return false
		}
		if file.Path == "" {
			continue
		}
		path := tspath.NormalizePath(file.Path)
		if path != canonical {
			return false
		}
		if file.CanonicalParentPath != "" {
			parent := tspath.GetDirectoryPath(path)
			physicalParent := tspath.NormalizePath(file.CanonicalParentPath)
			if parent != physicalParent || !isExactPOSIXIdentity(parent) {
				return false
			}
		}
	}
	return true
}

// frozenIdentityFS is a lock-free frozen IO view for snapshots whose planned
// directory and file identities map exclusively to themselves (exact POSIX
// paths on case-sensitive filesystems, or empty snapshots). Keeping it separate
// from frozenFileSystem avoids adding branches or fields to the non-identity
// hot path.
type frozenIdentityFS struct {
	vfs.FS
	files        map[string]struct{}
	identityDirs map[string]struct{}
}

func (f *frozenIdentityFS) hasFrozenIdentityDirAncestor(dir string) bool {
	if len(f.identityDirs) == 0 || tspath.GetRootLength(dir) != 1 {
		return false
	}
	for current := dir; current != ""; {
		if _, ok := f.identityDirs[current]; ok {
			return true
		}
		parent := tspath.GetDirectoryPath(current)
		if parent == current {
			break
		}
		current = parent
	}
	return false
}

func toRootedPath(raw string) tspath.RootedPath {
	if rooted, ok := tspath.TryRootedPathFromNormalized(raw); ok {
		return rooted
	}
	if tspath.HasTrailingDirectorySeparator(raw) && len(raw) > tspath.GetRootLength(raw) {
		return tspath.RootedPath(raw)
	}
	if rooted, ok := tspath.TryRootedPathFromAbsolute(raw); ok {
		return rooted
	}
	return tspath.RootedPath(raw)
}

func (f *frozenIdentityFS) ioPath(path string) string {
	normalized := tspath.NormalizePath(path)
	if tspath.HasTrailingDirectorySeparator(normalized) && len(normalized) > tspath.GetRootLength(normalized) {
		trimmed := tspath.RemoveTrailingDirectorySeparator(normalized)
		if f.hasFrozenIdentityDirAncestor(trimmed) {
			return trimmed
		}
	}
	return normalized
}

func (f *frozenIdentityFS) ioFilePath(path tspath.RootedFilePath) tspath.RootedFilePath {
	physical := f.ioPath(path.AsString())
	if physical == path.AsString() {
		return path
	}
	return tspath.RootedFilePathFromPath(toRootedPath(physical))
}

func (f *frozenIdentityFS) ioDirPath(path tspath.RootedDirectoryPath) tspath.RootedDirectoryPath {
	physical := f.ioPath(path.AsString())
	if physical == path.AsString() {
		return path
	}
	return tspath.RootedDirectoryPathFromPath(toRootedPath(physical))
}

func (f *frozenIdentityFS) ioRootedPath(path tspath.RootedPath) tspath.RootedPath {
	physical := f.ioPath(path.AsString())
	if physical == path.AsString() {
		return path
	}
	return toRootedPath(physical)
}

func (f *frozenIdentityFS) HasCachedMetadata() bool {
	return hostfs.HasCachedMetadata(f.FS)
}

var _ hostfs.OverlayManifestFS = (*frozenIdentityFS)(nil)

func (f *frozenIdentityFS) HasOverlayPackageJSON(probe hostfs.OverlayManifestProbe) bool {
	return f != nil && probe.Has(f.FS)
}

func (f *frozenIdentityFS) HasVirtualOverlayEntries() bool {
	return f != nil && hostfs.HasVirtualOverlayEntries(f.FS)
}

func (f *frozenIdentityFS) NextSourceFS() vfs.FS {
	view := *f
	view.FS = hostfs.NextSourceFS(f.FS)
	return &view
}

func (f *frozenIdentityFS) InvalidateSourceFS(timestampsOnly bool) {
	hostfs.InvalidateSourceFS(f.FS, timestampsOnly)
}

func (f *frozenIdentityFS) FileExists(path tspath.RootedFilePath) bool {
	return f.FS.FileExists(f.ioFilePath(path))
}

func (f *frozenIdentityFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	return f.FS.ReadFile(f.ioFilePath(path))
}

func (f *frozenIdentityFS) ReadSourceBOM(path string) (bool, error) {
	return utils.ReadSourceBOM(f.FS, f.ioPath(path))
}

func (f *frozenIdentityFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	return f.FS.DirectoryExists(f.ioDirPath(path))
}

func (f *frozenIdentityFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	return f.FS.GetAccessibleEntries(f.ioDirPath(path))
}

func (f *frozenIdentityFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) hostfs.AccessibleDirectoryEntries {
	return hostfs.GetAccessibleEntriesWithCompleteness(f.FS, f.ioDirPath(path))
}

func (f *frozenIdentityFS) CachedAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) (hostfs.AccessibleDirectoryEntries, bool) {
	if f == nil {
		return hostfs.AccessibleDirectoryEntries{}, false
	}
	return hostfs.CachedAccessibleEntriesWithCompleteness(f.FS, f.ioDirPath(path))
}

func (f *frozenIdentityFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	return f.FS.Stat(f.ioRootedPath(path))
}

func (f *frozenIdentityFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	normalized := tspath.NormalizePath(path.AsString())
	if len(f.files) > 0 {
		if _, ok := f.files[normalized]; ok {
			return toRootedPath(normalized)
		}
	}
	if tspath.HasTrailingDirectorySeparator(normalized) && len(normalized) > tspath.GetRootLength(normalized) {
		trimmed := tspath.RemoveTrailingDirectorySeparator(normalized)
		if f.hasFrozenIdentityDirAncestor(trimmed) {
			normalized = trimmed
		}
	}
	if normalized == path.AsString() {
		return f.FS.Realpath(path)
	}
	return f.FS.Realpath(toRootedPath(normalized))
}

func (f *frozenIdentityFS) WriteFile(path tspath.RootedFilePath, data string) error {
	return f.FS.WriteFile(f.ioFilePath(path), data)
}

func (f *frozenIdentityFS) AppendFile(path tspath.RootedFilePath, data string) error {
	return f.FS.AppendFile(f.ioFilePath(path), data)
}

func (f *frozenIdentityFS) Remove(path tspath.RootedPath) error {
	return f.FS.Remove(f.ioRootedPath(path))
}

func (f *frozenIdentityFS) Chtimes(path tspath.RootedPath, atime time.Time, mtime time.Time) error {
	return f.FS.Chtimes(f.ioRootedPath(path), atime, mtime)
}

// frozenFileSystem projects immutable planning identities. Only path projection
// is memoized; existence, contents and non-frozen Realpath results use the live FS.
type frozenFileSystem struct {
	vfs.FS
	files           map[string]string
	parents         map[string]string
	foldedFiles     map[string]string
	foldedParents   map[string]string
	keyPrefix       string
	foldedKeyPrefix string
	pathLimit       int
	dirLimit        int
	seed            maphash.Seed
	shards          *[frozenPathShardCount]frozenPathShard
}

const (
	frozenPathShardCount = 64
	frozenShardPathLimit = 256
	frozenShardDirLimit  = 256
)

func frozenShardLimit(entries int, floor int) int {
	return max(floor, (entries*2+frozenPathShardCount-1)/frozenPathShardCount)
}

type frozenPathShard struct {
	mu    sync.RWMutex
	paths map[string]frozenPath
	dirs  map[string]string
}

type frozenPath struct {
	path string
	file bool
}

// Fold only the varying suffix of paths in this view. In particular, an
// uppercase request directory must not allocate a complete lowercase string
// for every otherwise-lowercase dependency lookup. Roots and non-disk paths
// retain the full-key algorithm.
func frozenKeyPrefix(groups ...map[string]string) string {
	var prefix string
	first := true
	for _, paths := range groups {
		for path := range paths {
			if !tspath.IsRootedDiskPath(path) {
				return ""
			}
			if first {
				prefix = path
				first = false
			}
			length := min(len(prefix), len(path)-1)
			index := 0
			for index < length && prefix[index] == path[index] {
				index++
			}
			prefix = prefix[:index]
		}
	}
	prefix = prefix[:strings.LastIndexByte(prefix, '/')+1]
	if len(prefix) <= tspath.GetRootLength(prefix) {
		return ""
	}
	return prefix
}

// A folded spelling is usable only when all known exact spellings agree on
// one physical identity. An empty value permanently disables an ambiguous key.
func foldedFrozenPaths(paths map[string]string, prefix string) map[string]string {
	if len(paths) == 0 {
		return nil
	}
	folded := make(map[string]string, len(paths))
	for path, physical := range paths {
		id := tspath.CaseInsensitive.Canonicalize(strings.TrimPrefix(path, prefix))
		if existing, ok := folded[id]; !ok {
			folded[id] = physical
		} else if config.ExactPathID(existing) != config.ExactPathID(physical) {
			folded[id] = ""
		}
	}
	return folded
}

func (f *frozenFileSystem) foldedKey(path string) string {
	if suffix, ok := strings.CutPrefix(path, f.keyPrefix); ok {
		return tspath.CaseInsensitive.Canonicalize(suffix)
	}
	// Fold before removing a differently-cased prefix: Unicode folding can
	// change byte lengths, including inside the prefix itself.
	folded := tspath.CaseInsensitive.Canonicalize(path)
	if suffix, ok := strings.CutPrefix(folded, f.foldedKeyPrefix); ok {
		return suffix
	}
	return ""
}

func (f *frozenFileSystem) ioPath(path string) string {
	physical, _ := f.resolvePath(path)
	return physical
}

func (f *frozenFileSystem) shardFor(key string) *frozenPathShard {
	return &f.shards[maphash.String(f.seed, key)&(frozenPathShardCount-1)]
}

// Retain just the path bytes, even when a key borrows a larger source buffer.
// Identity projections only need one copy.
func cloneProjection(key, physical string) (string, string) {
	if key == physical {
		path := strings.Clone(key)
		return path, path
	}
	return strings.Clone(key), strings.Clone(physical)
}

// resolvePath also reports frozen file identities: Realpath must return those
// directly instead of observing a file alias again in the underlying FS.
func (f *frozenFileSystem) resolvePath(path string) (string, bool) {
	// The frozen table already owns exact target spellings. Only derived
	// projections need space in the bounded shard cache.
	if physical, ok := f.files[path]; ok {
		return physical, true
	}
	shard := f.shardFor(path)
	shard.mu.RLock()
	cached, ok := shard.paths[path]
	full := len(shard.paths) >= f.pathLimit
	shard.mu.RUnlock()
	if ok {
		return cached.path, cached.file
	}
	physical, file := f.computePath(path)
	if !full {
		shard.mu.Lock()
		if len(shard.paths) < f.pathLimit {
			if shard.paths == nil {
				shard.paths = make(map[string]frozenPath)
			}
			key, value := cloneProjection(path, physical)
			shard.paths[key] = frozenPath{path: value, file: file}
		}
		shard.mu.Unlock()
	}
	return physical, file
}

func (f *frozenFileSystem) resolveDirectory(dir string) string {
	shard := f.shardFor(dir)
	shard.mu.RLock()
	cached, ok := shard.dirs[dir]
	full := len(shard.dirs) >= f.dirLimit
	shard.mu.RUnlock()
	if ok {
		return cached
	}
	physical := f.computeDirectory(dir)
	if !full {
		shard.mu.Lock()
		if len(shard.dirs) < f.dirLimit {
			if shard.dirs == nil {
				shard.dirs = make(map[string]string)
			}
			key, value := cloneProjection(dir, physical)
			shard.dirs[key] = value
		}
		shard.mu.Unlock()
	}
	return physical
}

func (f *frozenFileSystem) computeDirectory(dir string) string {
	diskPath := tspath.IsRootedDiskPath(dir)
	id := hostfs.NormalizeAbsoluteDrive(dir)
	if !diskPath {
		id = config.ExactPathID(dir)
	}
	return f.projectAncestors(dir, diskPath, id, "", len(f.foldedParents) == 0)
}

func (f *frozenFileSystem) computePath(path string) (string, bool) {
	normalized := tspath.NormalizePath(path)
	diskPath := tspath.IsRootedDiskPath(normalized)
	id := hostfs.NormalizeAbsoluteDrive(normalized)
	if !diskPath {
		id = config.ExactPathID(normalized)
	}
	if physical, ok := f.files[id]; ok {
		return physical, true
	}
	// Fold a disk path once, then walk its ancestors independently. A
	// Unicode case fold can change byte lengths, so never slice one spelling
	// using offsets from the other.
	folded := ""
	foldedKnown := len(f.foldedParents) == 0
	if len(f.foldedFiles) != 0 {
		folded = f.foldedKey(id)
		foldedKnown = true
		if physical := f.foldedFiles[folded]; physical != "" {
			return physical, true
		}
	}
	// Normalize before choosing an anchor. In particular, ../outside in an
	// aliased tsconfig keeps its lexical sibling rather than the physical one.
	if len(f.parents) == 0 {
		return normalized, false
	}
	_, exactParent := f.parents[id]
	if !diskPath || tspath.HasTrailingDirectorySeparator(normalized) || exactParent {
		return f.projectAncestors(normalized, diskPath, id, folded, foldedKnown), false
	}
	if !foldedKnown {
		folded = f.foldedKey(id)
		foldedKnown = true
	}
	if folded != "" && f.foldedParents[folded] != "" {
		return f.projectAncestors(normalized, diskPath, id, folded, foldedKnown), false
	}
	parent := tspath.GetDirectoryPath(normalized)
	if parent == "" || parent == normalized {
		return normalized, false
	}
	physicalParent := f.resolveDirectory(parent)
	if physicalParent == parent {
		return normalized, false
	}
	return joinPhysicalChild(physicalParent, tspath.GetBaseFileName(normalized)), false
}

func joinPhysicalChild(physicalParent, base string) string {
	return tspath.EnsureTrailingDirectorySeparator(physicalParent) + base
}

func resolveRelativeChild(base, relative string) string {
	if relative != "" && tspath.GetRootLength(relative) > 0 {
		relative = "./" + relative
	}
	return tspath.ResolvePath(base, relative)
}

func (f *frozenFileSystem) projectAncestors(path string, diskPath bool, id string, folded string, foldedKnown bool) string {
	directory := path
	if len(directory) > tspath.GetRootLength(directory) && tspath.HasTrailingDirectorySeparator(directory) {
		// A trailing separator still addresses this directory, not its parent.
		directory = tspath.RemoveTrailingDirectorySeparator(directory)
		id = tspath.RemoveTrailingDirectorySeparator(id)
		if foldedKnown {
			folded = tspath.RemoveTrailingDirectorySeparator(folded)
		}
	}
	for directory != "" {
		physical, ok := f.parents[id]
		if !ok {
			if !foldedKnown {
				folded = f.foldedKey(id)
				foldedKnown = true
			}
			if folded != "" {
				physical = f.foldedParents[folded]
				ok = physical != ""
			}
		}
		if ok {
			if physical == directory {
				// Relative-path projection drops a trailing separator, except at
				// a filesystem root. Preserve that spelling without rebuilding it.
				if len(path) > tspath.GetRootLength(path) {
					path = tspath.RemoveTrailingDirectorySeparator(path)
				}
				return path
			}
			relative := tspath.GetRelativePathFromDirectory(directory, path, tspath.CaseSensitive)
			return resolveRelativeChild(physical, relative)
		}
		parent := tspath.GetDirectoryPath(directory)
		if parent == directory {
			break
		}
		directory = parent
		if diskPath {
			id = tspath.GetDirectoryPath(id)
			if folded != "" {
				if f.keyPrefix == "" {
					folded = tspath.GetDirectoryPath(folded)
				} else if index := strings.LastIndexByte(folded, '/'); index >= 0 {
					// A suffix such as c:/child is an ordinary directory here,
					// not a new drive root.
					folded = folded[:index]
				} else {
					folded = ""
				}
			}
		} else {
			// Relative paths and URLs have distinct root/key rules. Keep their
			// identity semantics without adding that work to disk-path IO.
			id = config.ExactPathID(directory)
			folded = ""
			foldedKnown = len(f.foldedParents) == 0
		}
	}
	return path
}

func (f *frozenFileSystem) ioFilePath(path tspath.RootedFilePath) tspath.RootedFilePath {
	physical := f.ioPath(path.AsString())
	if physical == path.AsString() {
		return path
	}
	return tspath.RootedFilePathFromPath(toRootedPath(physical))
}

func (f *frozenFileSystem) ioDirPath(path tspath.RootedDirectoryPath) tspath.RootedDirectoryPath {
	physical := f.ioPath(path.AsString())
	if physical == path.AsString() {
		return path
	}
	return tspath.RootedDirectoryPathFromPath(toRootedPath(physical))
}

func (f *frozenFileSystem) ioRootedPath(path tspath.RootedPath) tspath.RootedPath {
	physical := f.ioPath(path.AsString())
	if physical == path.AsString() {
		return path
	}
	return toRootedPath(physical)
}

func (f *frozenFileSystem) HasCachedMetadata() bool {
	return hostfs.HasCachedMetadata(f.FS)
}

var _ hostfs.OverlayManifestFS = (*frozenFileSystem)(nil)

func (f *frozenFileSystem) HasOverlayPackageJSON(probe hostfs.OverlayManifestProbe) bool {
	return f != nil && probe.Has(f.FS)
}

func (f *frozenFileSystem) HasVirtualOverlayEntries() bool {
	return f != nil && hostfs.HasVirtualOverlayEntries(f.FS)
}

func (f *frozenFileSystem) NextSourceFS() vfs.FS {
	view := *f
	view.FS = hostfs.NextSourceFS(f.FS)
	return &view
}

func (f *frozenFileSystem) InvalidateSourceFS(timestampsOnly bool) {
	hostfs.InvalidateSourceFS(f.FS, timestampsOnly)
}

func (f *frozenFileSystem) FileExists(path tspath.RootedFilePath) bool {
	return f.FS.FileExists(f.ioFilePath(path))
}

func (f *frozenFileSystem) ReadFile(path tspath.RootedFilePath) (string, bool) {
	return f.FS.ReadFile(f.ioFilePath(path))
}

func (f *frozenFileSystem) ReadSourceBOM(path string) (bool, error) {
	return utils.ReadSourceBOM(f.FS, f.ioPath(path))
}

func (f *frozenFileSystem) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	return f.FS.DirectoryExists(f.ioDirPath(path))
}

func (f *frozenFileSystem) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	return f.FS.GetAccessibleEntries(f.ioDirPath(path))
}

func (f *frozenFileSystem) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) hostfs.AccessibleDirectoryEntries {
	return hostfs.GetAccessibleEntriesWithCompleteness(f.FS, f.ioDirPath(path))
}

func (f *frozenFileSystem) CachedAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) (hostfs.AccessibleDirectoryEntries, bool) {
	if f == nil {
		return hostfs.AccessibleDirectoryEntries{}, false
	}
	return hostfs.CachedAccessibleEntriesWithCompleteness(f.FS, f.ioDirPath(path))
}

func (f *frozenFileSystem) Stat(path tspath.RootedPath) vfs.FileInfo {
	return f.FS.Stat(f.ioRootedPath(path))
}

func (f *frozenFileSystem) Realpath(path tspath.RootedPath) tspath.RootedPath {
	physical, frozenFile := f.resolvePath(path.AsString())
	if frozenFile {
		return toRootedPath(physical)
	}
	if physical == path.AsString() {
		return f.FS.Realpath(path)
	}
	return f.FS.Realpath(toRootedPath(physical))
}

func (f *frozenFileSystem) WriteFile(path tspath.RootedFilePath, data string) error {
	return f.FS.WriteFile(f.ioFilePath(path), data)
}

func (f *frozenFileSystem) AppendFile(path tspath.RootedFilePath, data string) error {
	return f.FS.AppendFile(f.ioFilePath(path), data)
}

func (f *frozenFileSystem) Remove(path tspath.RootedPath) error {
	return f.FS.Remove(f.ioRootedPath(path))
}

func (f *frozenFileSystem) Chtimes(path tspath.RootedPath, atime time.Time, mtime time.Time) error {
	return f.FS.Chtimes(f.ioRootedPath(path), atime, mtime)
}
