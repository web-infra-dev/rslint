package hostfs

import (
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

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

// CachedAccessibleDirectoryEntriesFS is implemented by VFS wrappers that cache
// directory listings and can report an already-cached listing without issuing
// any underlying filesystem calls on cache miss.
type CachedAccessibleDirectoryEntriesFS interface {
	CachedAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) (AccessibleDirectoryEntries, bool)
}

// CachedAccessibleEntriesWithCompleteness returns an already-cached directory
// listing for path from fsys without triggering a cold directory read. It
// returns ok == false whenever no cached listing is available or when an
// uncached overlay layer may supply virtual entries outside the cached listing.
func CachedAccessibleEntriesWithCompleteness(fsys vfs.FS, path tspath.RootedDirectoryPath) (AccessibleDirectoryEntries, bool) {
	for depth := 0; !isNilFS(fsys) && depth < maxOverlayUnwrapDepth; depth++ {
		if cached, ok := fsys.(CachedAccessibleDirectoryEntriesFS); ok {
			return cached.CachedAccessibleEntriesWithCompleteness(path)
		}
		if overlay, ok := fsys.(*OverlayVFS); ok {
			if len(overlay.VirtualFiles) > 0 {
				return AccessibleDirectoryEntries{}, false
			}
			fsys = overlay.fs
			continue
		}
		if provider, ok := fsys.(SourceSnapshotFSProvider); ok {
			if next := provider.SourceSnapshotFS(); !isNilFS(next) && !sameComparableFS(next, fsys) {
				fsys = next
				continue
			}
		}
		return AccessibleDirectoryEntries{}, false
	}
	return AccessibleDirectoryEntries{}, false
}

// HasVirtualOverlayEntries reports whether fsys or any wrapped filesystem
// contains an [OverlayVFS] with at least one virtual file entry.
func HasVirtualOverlayEntries(fsys vfs.FS) bool {
	for depth := 0; !isNilFS(fsys) && depth < maxOverlayUnwrapDepth; depth++ {
		if checker, ok := fsys.(interface{ HasVirtualOverlayEntries() bool }); ok {
			return checker.HasVirtualOverlayEntries()
		}
		switch current := fsys.(type) {
		case *OverlayVFS:
			if current == nil {
				return false
			}
			if len(current.VirtualFiles) > 0 {
				return true
			}
			fsys = current.fs
			continue
		case *bundledBOMSourceFS:
			if current == nil {
				return false
			}
			fsys = current.base
			continue
		case *cachedBOMSourceFS:
			if current == nil {
				return false
			}
			fsys = current.FS
			continue
		case *bomTrackingDiskFS:
			if current == nil {
				return false
			}
			fsys = current.FS
			continue
		}
		if provider, ok := fsys.(SourceSnapshotFSProvider); ok {
			if next := provider.SourceSnapshotFS(); !isNilFS(next) && !sameComparableFS(next, fsys) {
				fsys = next
				continue
			}
		}
		if baseProvider, ok := fsys.(interface{ BaseFS() vfs.FS }); ok {
			if next := baseProvider.BaseFS(); !isNilFS(next) && !sameComparableFS(next, fsys) {
				fsys = next
				continue
			}
		}
		return false
	}
	return false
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
	if fsys == nil {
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
	for fsys != nil {
		switch current := fsys.(type) {
		case *OverlayVFS:
			return current.directoryEntriesComplete(path, entries)
		case *bundledBOMSourceFS:
			if current == nil {
				return false
			}
			if bundled.IsBundled(path.AsString()) {
				return true
			}
			fsys = current.base
			continue
		case *cachedBOMSourceFS:
			if current == nil {
				return false
			}
			fsys = current.FS
			continue
		case *bomTrackingDiskFS:
			if current == nil {
				return false
			}
			fsys = current.FS
			continue
		}
		if checker, ok := fsys.(directoryEntriesCompletenessFS); ok {
			return checker.directoryEntriesComplete(path, entries)
		}
		if provider, ok := fsys.(SourceSnapshotFSProvider); ok {
			next := provider.SourceSnapshotFS()
			if next == nil || next == fsys {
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
	for fsys != nil {
		switch current := fsys.(type) {
		case *OverlayVFS:
			return true
		case *bundledBOMSourceFS:
			if current == nil {
				return false
			}
			if bundled.IsBundled(path.AsString()) {
				return false
			}
			fsys = current.base
			continue
		case *cachedBOMSourceFS:
			if current == nil {
				return false
			}
			fsys = current.FS
			continue
		case *bomTrackingDiskFS:
			if current == nil {
				return false
			}
			fsys = current.FS
			continue
		}
		if _, ok := fsys.(directoryEntriesCompletenessFS); ok {
			return true
		}
		if provider, ok := fsys.(SourceSnapshotFSProvider); ok {
			next := provider.SourceSnapshotFS()
			if next == nil || next == fsys {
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
