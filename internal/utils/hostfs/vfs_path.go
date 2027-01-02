package hostfs

import (
	"reflect"
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

// SourceSnapshotFSProvider unwraps pure query-coalescing VFS views (such as
// parallel Realpath wrappers) whose ReadFile behavior delegates unchanged to
// an underlying request-scoped VFS instance.
type SourceSnapshotFSProvider interface {
	SourceSnapshotFS() vfs.FS
}

// SourceSnapshotIdentity unwraps transparent views to the innermost
// pointer that owns the bytes. A wrapper over a value filesystem can keep
// its own snapshots but cannot identify other wrappers as the same view.
func SourceSnapshotIdentity(fs vfs.FS) vfs.FS {
	var owner vfs.FS
	for depth := 0; fs != nil && depth < MaxOverlayUnwrapDepth; depth++ {
		if reflect.TypeOf(fs).Kind() == reflect.Pointer {
			if reflect.ValueOf(fs).IsNil() {
				return nil
			}
			owner = fs
		}
		provider, ok := fs.(SourceSnapshotFSProvider)
		if !ok {
			return owner
		}
		next := provider.SourceSnapshotFS()
		if SameComparableFS(next, fs) {
			return owner
		}
		fs = next
	}
	return nil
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

type singleFlightPending struct {
	wg sync.WaitGroup
}

// SingleFlightQuery coalesces concurrent lookups for the same key in cache.
// In-flight entries are stored as an unexported pending flight marker so
// concurrent callers wait until the owner publishes the final value without
// colliding with any caller result type (including *sync.WaitGroup), and a
// panicking query cleans up its flight so waiting callers retry instead of
// hanging. When cloneKey is non-nil, keys are cloned before storing to avoid
// pinning caller buffers.
func SingleFlightQuery[K comparable, V any](cache *sync.Map, key K, cloneKey func(K) K, query func(K) V) V {
	for {
		if entry, ok := cache.Load(key); ok {
			if pending, ok := entry.(*singleFlightPending); ok {
				pending.wg.Wait()
				continue
			}
			if entry == nil {
				var zero V
				return zero
			}
			return entry.(V) //nolint:forcetypeassert // Each private map holds only pending flights and its query result type.
		}
		clonedKey := key
		if cloneKey != nil {
			clonedKey = cloneKey(key)
		}
		pending := &singleFlightPending{}
		pending.wg.Add(1)
		if _, loaded := cache.LoadOrStore(clonedKey, pending); loaded {
			continue
		}
		completed := false
		defer func() {
			if !completed {
				cache.CompareAndDelete(clonedKey, pending)
			}
			pending.wg.Done()
		}()
		value := query(clonedKey)
		cache.CompareAndSwap(clonedKey, pending, value)
		completed = true
		return value
	}
}

// CloneRootedPath returns an independently allocated copy of p so map keys
// never pin larger caller string buffers.
func CloneRootedPath(p tspath.RootedPath) tspath.RootedPath {
	return tspath.RootedPath(strings.Clone(p.AsString()))
}

// CloneRootedDirectoryPath returns an independently allocated copy of p so map
// keys never pin larger caller string buffers.
func CloneRootedDirectoryPath(p tspath.RootedDirectoryPath) tspath.RootedDirectoryPath {
	return tspath.RootedDirectoryPath(strings.Clone(p.AsString()))
}

// CaseSensitivityFromBool converts a boolean flag to tspath.CaseSensitivity.
func CaseSensitivityFromBool(useCaseSensitive bool) tspath.CaseSensitivity {
	if useCaseSensitive {
		return tspath.CaseSensitive
	}
	return tspath.CaseInsensitive
}

// VFSCaseSensitivity returns fsys.CaseSensitivity(), defaulting to
// tspath.CaseSensitive when fsys is nil.
func VFSCaseSensitivity(fsys vfs.FS) tspath.CaseSensitivity {
	if fsys == nil {
		return tspath.CaseSensitive
	}
	return fsys.CaseSensitivity()
}

// VFSCaseSensitive reports whether fsys uses case-sensitive file names,
// defaulting to true when fsys is nil.
func VFSCaseSensitive(fsys vfs.FS) bool {
	return VFSCaseSensitivity(fsys).IsCaseSensitive()
}

// RootedDirectoryPath converts an absolute directory path to a
// tspath.RootedDirectoryPath.
func RootedDirectoryPath(dir string) (tspath.RootedDirectoryPath, bool) {
	if rooted, ok := tspath.TryRootedPathFromAbsolute(dir); ok {
		return tspath.RootedDirectoryPathFromPath(rooted), true
	}
	return "", false
}

// PathKey resolves filePath (optionally against currentDirectory) and returns
// its canonical tspath.PathKey under cs.
func PathKey(filePath string, currentDirectory string, cs tspath.CaseSensitivity) tspath.PathKey {
	if filePath == "" {
		return ""
	}
	var normalized string
	if currentDirectory != "" {
		if cwd, ok := RootedDirectoryPath(currentDirectory); ok {
			normalized = tspath.GetNormalizedAbsolutePath(filePath, cwd)
		} else {
			normalized = tspath.ResolvePath(currentDirectory, filePath)
		}
	} else {
		normalized = tspath.GetNormalizedAbsolutePath(filePath, "")
	}
	if rooted, ok := tspath.TryRootedPathFromNormalized(normalized); ok {
		return cs.PathKey(rooted)
	}
	if rooted, ok := tspath.TryRootedPathFromAbsolute(normalized); ok {
		return cs.PathKey(rooted)
	}
	return tspath.PathKey(cs.Canonicalize(normalized))
}

// VFSRealpath resolves path via fsys.Realpath when path is a valid absolute path.
func VFSRealpath(fsys vfs.FS, path string) string {
	if fsys == nil {
		return ""
	}
	if rooted, ok := tspath.TryRootedPathFromAbsolute(path); ok {
		return fsys.Realpath(rooted).AsString()
	}
	return ""
}

// VFSStat stats path via fsys.Stat when path is a valid absolute path.
func VFSStat(fsys vfs.FS, path string) vfs.FileInfo {
	if fsys == nil {
		return nil
	}
	if rooted, ok := tspath.TryRootedPathFromAbsolute(path); ok {
		return fsys.Stat(rooted)
	}
	return nil
}

// VFSFileExists reports whether path exists as a file in fsys.
func VFSFileExists(fsys vfs.FS, path string) bool {
	if fsys == nil {
		return false
	}
	if rooted, ok := tspath.TryRootedFilePathFromAbsolute(path); ok {
		return fsys.FileExists(rooted)
	}
	return false
}

// VFSDirectoryExists reports whether path exists as a directory in fsys.
func VFSDirectoryExists(fsys vfs.FS, path string) bool {
	if fsys == nil {
		return false
	}
	if rooted, ok := RootedDirectoryPath(path); ok {
		return fsys.DirectoryExists(rooted)
	}
	return false
}

// VFSGetAccessibleEntries lists entries in path via fsys.GetAccessibleEntries.
func VFSGetAccessibleEntries(fsys vfs.FS, path string) vfs.Entries {
	if fsys == nil {
		return vfs.Entries{}
	}
	if rooted, ok := RootedDirectoryPath(path); ok {
		return fsys.GetAccessibleEntries(rooted)
	}
	return vfs.Entries{}
}

// AccessibleDirectoryEntries pairs a directory's entries with whether the
// listing is complete enough to prove that unlisted names do not exist.
// When Complete is false (for example, an empty listing from an execute-only
// directory or an overlay listing merged over an unreadable base directory),
// callers may still enumerate Entries but must fall back to direct probes
// before treating unlisted names as absent.
type AccessibleDirectoryEntries struct {
	vfs.Entries
	Complete bool
}

// IsComplete reports whether the listing is complete and non-empty.
func (e AccessibleDirectoryEntries) IsComplete() bool {
	return e.Complete && hasDirectoryEntries(e.Entries)
}

func hasDirectoryEntries(entries vfs.Entries) bool {
	return len(entries.Files) > 0 || len(entries.Directories) > 0
}

// AccessibleDirectoryEntriesFS is implemented by VFS wrappers that know
// whether their directory listings are complete (for example, overlays or
// wrappers delegating to an underlying filesystem).
type AccessibleDirectoryEntriesFS interface {
	GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) AccessibleDirectoryEntries
}

// CachedDirectoryEntriesProbe bounds unwrap depth when delegating
// [CachedAccessibleDirectoryEntriesFS] lookups across VFS wrapper layers.
type CachedDirectoryEntriesProbe struct {
	depth int
}

// Lookup queries an already-cached directory listing for path from fsys while
// advancing the shared unwrap depth bound.
func (p CachedDirectoryEntriesProbe) Lookup(fsys vfs.FS, path tspath.RootedDirectoryPath) (AccessibleDirectoryEntries, bool) {
	return cachedAccessibleEntriesWithCompleteness(fsys, path, p.depth+1)
}

// CachedAccessibleDirectoryEntriesFS is implemented by VFS wrappers that cache
// directory listings (or forward lookups to a wrapped cache) and can report an
// already-cached listing without issuing any underlying filesystem calls on
// cache miss. Delegating wrappers should call probe.Lookup(child, path) so the
// unwrap depth bound is preserved across layers.
type CachedAccessibleDirectoryEntriesFS interface {
	CachedAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath, probe CachedDirectoryEntriesProbe) (AccessibleDirectoryEntries, bool)
}

// CachedAccessibleEntriesWithCompleteness returns an already-cached directory
// listing for path from fsys without triggering a cold directory read. It
// returns ok == false whenever no cached listing is available or when an
// uncached overlay layer may supply virtual entries outside the cached listing.
func CachedAccessibleEntriesWithCompleteness(fsys vfs.FS, path tspath.RootedDirectoryPath) (AccessibleDirectoryEntries, bool) {
	return cachedAccessibleEntriesWithCompleteness(fsys, path, 0)
}

// CachedDirectoryEntriesForwarder is implemented by VFS wrappers (such as
// bundled library overlays) that forward cached directory-entry lookups to an
// underlying filesystem without maintaining their own directory cache.
type CachedDirectoryEntriesForwarder interface {
	CachedAccessibleDirectoryEntriesFS
	CachedDirectoryEntriesTarget() vfs.FS
}

// SupportsCachedDirectoryEntries reports whether fsys (unwrapping empty
// overlays, forwarding wrappers, and transparent snapshot views) is backed by
// a [CachedAccessibleDirectoryEntriesFS] that can answer cached directory
// listings without cold filesystem reads.
func SupportsCachedDirectoryEntries(fsys vfs.FS) bool {
	for depth := 0; !IsNilFS(fsys) && depth < MaxOverlayUnwrapDepth; depth++ {
		if forwarder, ok := fsys.(CachedDirectoryEntriesForwarder); ok {
			next := forwarder.CachedDirectoryEntriesTarget()
			if IsNilFS(next) || SameComparableFS(next, fsys) {
				return false
			}
			fsys = next
			continue
		}
		if overlay, ok := fsys.(*OverlayVFS); ok {
			if len(overlay.VirtualFiles) > 0 {
				return false
			}
			fsys = overlay.fs
			continue
		}
		if _, ok := fsys.(CachedAccessibleDirectoryEntriesFS); ok {
			return true
		}
		if provider, ok := fsys.(SourceSnapshotFSProvider); ok {
			if next := provider.SourceSnapshotFS(); !IsNilFS(next) && !SameComparableFS(next, fsys) {
				fsys = next
				continue
			}
		}
		return false
	}
	return false
}

// DirectoryEntriesCompletenessProvider is implemented by VFS wrappers whose
// directory-entry completeness delegates to an underlying filesystem
// (delegate == true) or is complete directly for path (delegate == false).
type DirectoryEntriesCompletenessProvider interface {
	DirectoryEntriesCompletenessBase(path tspath.RootedDirectoryPath) (vfs.FS, bool)
}

func cachedAccessibleEntriesWithCompleteness(fsys vfs.FS, path tspath.RootedDirectoryPath, depth int) (AccessibleDirectoryEntries, bool) {
	for ; !IsNilFS(fsys) && depth < MaxOverlayUnwrapDepth; depth++ {
		if cached, ok := fsys.(CachedAccessibleDirectoryEntriesFS); ok {
			return cached.CachedAccessibleEntriesWithCompleteness(path, CachedDirectoryEntriesProbe{depth: depth})
		}
		if overlay, ok := fsys.(*OverlayVFS); ok {
			if len(overlay.VirtualFiles) > 0 {
				return AccessibleDirectoryEntries{}, false
			}
			fsys = overlay.fs
			continue
		}
		if provider, ok := fsys.(SourceSnapshotFSProvider); ok {
			if next := provider.SourceSnapshotFS(); !IsNilFS(next) && !SameComparableFS(next, fsys) {
				fsys = next
				continue
			}
		}
		return AccessibleDirectoryEntries{}, false
	}
	return AccessibleDirectoryEntries{}, false
}

type directoryEntriesCompletenessFS interface {
	directoryEntriesComplete(path tspath.RootedDirectoryPath, entries vfs.Entries) bool
}

// VFSGetAccessibleEntriesWithCompleteness lists entries in path via fsys and
// reports whether the listing can be trusted as complete proof that unlisted
// names are absent.
func VFSGetAccessibleEntriesWithCompleteness(fsys vfs.FS, path string) AccessibleDirectoryEntries {
	if fsys == nil {
		return AccessibleDirectoryEntries{}
	}
	rooted, ok := RootedDirectoryPath(path)
	if !ok {
		return AccessibleDirectoryEntries{}
	}
	return GetAccessibleEntriesWithCompleteness(fsys, rooted)
}

// GetAccessibleEntriesWithCompleteness lists entries in path via fsys and
// reports whether the listing can be trusted as complete proof that unlisted
// names are absent. Wrappers implementing [AccessibleDirectoryEntriesFS] should
// delegate to this helper so completeness is preserved across layers.
func GetAccessibleEntriesWithCompleteness(fsys vfs.FS, path tspath.RootedDirectoryPath) AccessibleDirectoryEntries {
	return getAccessibleEntriesComplete(fsys, path)
}

// DirectoryEntriesComplete reports whether pre-fetched entries for path from
// fsys can be trusted as complete proof that unlisted names are absent without
// performing a fresh directory read. It returns false conservatively whenever
// completeness cannot be proven from pre-fetched entries alone; prefer
// [GetAccessibleEntriesWithCompleteness] for atomic single-observation reads.
func DirectoryEntriesComplete(fsys vfs.FS, path tspath.RootedDirectoryPath, entries vfs.Entries) bool {
	return directoryEntriesComplete(fsys, path, entries)
}

func getAccessibleEntriesComplete(fsys vfs.FS, path tspath.RootedDirectoryPath) AccessibleDirectoryEntries {
	if IsNilFS(fsys) {
		return AccessibleDirectoryEntries{}
	}
	if completer, ok := fsys.(AccessibleDirectoryEntriesFS); ok {
		return completer.GetAccessibleEntriesWithCompleteness(path)
	}
	entries := fsys.GetAccessibleEntries(path)
	return AccessibleDirectoryEntries{
		Entries:  entries,
		Complete: directoryEntriesComplete(fsys, path, entries),
	}
}

func directoryEntriesComplete(fsys vfs.FS, path tspath.RootedDirectoryPath, entries vfs.Entries) bool {
	if !hasDirectoryEntries(entries) {
		return false
	}
	for depth := 0; fsys != nil; depth++ {
		if IsNilFS(fsys) {
			return false
		}
		if depth >= MaxOverlayUnwrapDepth {
			return false
		}
		if overlay, ok := fsys.(*OverlayVFS); ok {
			return overlay.directoryEntriesComplete(path, entries)
		}
		if provider, ok := fsys.(DirectoryEntriesCompletenessProvider); ok {
			next, delegate := provider.DirectoryEntriesCompletenessBase(path)
			if !delegate {
				return true
			}
			if SameComparableFS(next, fsys) {
				return false
			}
			fsys = next
			continue
		}
		if checker, ok := fsys.(directoryEntriesCompletenessFS); ok {
			return checker.directoryEntriesComplete(path, entries)
		}
		if provider, ok := fsys.(SourceSnapshotFSProvider); ok {
			next := provider.SourceSnapshotFS()
			if next == nil || SameComparableFS(next, fsys) {
				return true
			}
			fsys = next
			continue
		}
		if _, ok := fsys.(AccessibleDirectoryEntriesFS); ok {
			// Never re-read an AccessibleDirectoryEntriesFS to infer completeness
			// for pre-fetched entries: a fresh observation could disagree with
			// the listing already returned to the caller.
			return false
		}
		return true
	}
	return true
}

func mayHavePartialDirectoryEntries(fsys vfs.FS, path tspath.RootedDirectoryPath) bool {
	for depth := 0; fsys != nil; depth++ {
		if IsNilFS(fsys) {
			return false
		}
		if depth >= MaxOverlayUnwrapDepth {
			return true
		}
		if _, ok := fsys.(*OverlayVFS); ok {
			return true
		}
		if provider, ok := fsys.(DirectoryEntriesCompletenessProvider); ok {
			next, delegate := provider.DirectoryEntriesCompletenessBase(path)
			if !delegate {
				return false
			}
			if SameComparableFS(next, fsys) {
				return true
			}
			fsys = next
			continue
		}
		if _, ok := fsys.(directoryEntriesCompletenessFS); ok {
			return true
		}
		if provider, ok := fsys.(SourceSnapshotFSProvider); ok {
			next := provider.SourceSnapshotFS()
			if next == nil || SameComparableFS(next, fsys) {
				return false
			}
			fsys = next
			continue
		}
		if _, ok := fsys.(AccessibleDirectoryEntriesFS); ok {
			return true
		}
		return false
	}
	return false
}
