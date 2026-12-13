package hostfs

import (
	"os"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

// DirectoryIdentity keeps one directory's caller-visible and physical paths.
// CanonicalPath can be omitted when the caller has not frozen a physical path.
type DirectoryIdentity struct {
	LexicalPath   string
	CanonicalPath string
}

// DirectorySearchBoundary projects root onto directory's lexical parent chain.
// Exact lexical ancestry wins for this root, including links below it. Otherwise
// lexical ancestors establish physical directory ancestry and locate the
// equivalent boundary without assuming equal directory depths.
// A false result means the directory is outside this root. Neither global case
// policy nor leaf file identity participates in this directory-only operation.
func DirectorySearchBoundary(directory, root DirectoryIdentity, fsys vfs.FS) (string, bool) {
	normalizeDirectory := func(path string) string {
		path = ExactPathID(path)
		for len(path) > tspath.GetRootLength(path) && tspath.HasTrailingDirectorySeparator(path) {
			path = tspath.RemoveTrailingDirectorySeparator(path)
		}
		return path
	}
	directory.LexicalPath = normalizeDirectory(directory.LexicalPath)
	root.LexicalPath = normalizeDirectory(root.LexicalPath)
	if directory.LexicalPath == "" || root.LexicalPath == "" {
		return "", false
	}
	containsExact := func(parent, child string) bool {
		return tspath.ContainsPath(parent, child, tspath.CaseSensitive)
	}
	if containsExact(root.LexicalPath, directory.LexicalPath) {
		return root.LexicalPath, true
	}
	physicalDirectory := directory.CanonicalPath
	if physicalDirectory == "" {
		physicalDirectory = directory.LexicalPath
		if physical := VFSRealpath(fsys, physicalDirectory); physical != "" {
			physicalDirectory = physical
		}
	}
	physicalRoot := root.CanonicalPath
	if physicalRoot == "" {
		physicalRoot = root.LexicalPath
		if physical := VFSRealpath(fsys, physicalRoot); physical != "" {
			physicalRoot = physical
		}
	}
	physicalDirectory, physicalRoot = normalizeDirectory(physicalDirectory), normalizeDirectory(physicalRoot)
	rootInfo := VFSStat(fsys, physicalRoot)
	sameRoot := func(path string) bool {
		if normalizeDirectory(path) == physicalRoot {
			return true
		}
		if rootInfo == nil || !rootInfo.IsDir() {
			return false
		}
		info := VFSStat(fsys, path)
		return info != nil && info.IsDir() && os.SameFile(rootInfo, info)
	}
	containsPhysical := func(path string) bool {
		path = normalizeDirectory(path)
		if containsExact(physicalRoot, path) {
			return true
		}
		if rootInfo == nil || !rootInfo.IsDir() {
			return false
		}
		for ancestor := path; ; ancestor = tspath.GetDirectoryPath(ancestor) {
			if sameRoot(ancestor) {
				return true
			}
			if tspath.GetDirectoryPath(ancestor) == ancestor {
				return false
			}
		}
	}
	boundary := ""
	for ancestor := directory.LexicalPath; ; ancestor = tspath.GetDirectoryPath(ancestor) {
		physical := physicalDirectory
		if ancestor != directory.LexicalPath {
			if fsys == nil {
				break
			}
			physical = VFSRealpath(fsys, ancestor)
		}
		if physical != "" && containsPhysical(physical) {
			boundary = ancestor
		}
		if tspath.GetDirectoryPath(ancestor) == ancestor {
			break
		}
	}
	return boundary, boundary != ""
}

// ExactPathID normalizes a path without consulting the filesystem or folding
// directory and file names. Only absolute Windows drive spelling is folded.
func ExactPathID(filePath string) string {
	// Bare Windows drive-relative paths like "C:" are not rooted paths; preserve
	// their drive spelling instead of letting NormalizePath append "/".
	if len(filePath) == 2 && tspath.IsVolumeCharacter(filePath[0]) && filePath[1] == ':' {
		return filePath
	}
	var normalized string
	if tspath.IsRootedDiskPath(filePath) {
		normalized = tspath.NormalizePath(filePath)
	} else {
		normalized = tspath.GetNormalizedAbsolutePath(filePath, "")
	}
	return NormalizeAbsoluteDrive(normalized)
}

// NormalizeAbsoluteDrive gives absolute Windows paths a consistent drive
// spelling without changing directory names, file names, or path separators.
// Callers remain responsible for resolving or normalizing the rest of the path.
func NormalizeAbsoluteDrive(filePath string) string {
	// SplitVolumePath also accepts drive-relative paths. Keep those spellings
	// intact, and avoid rebuilding paths whose volume is already canonical.
	volume, path, ok := tspath.SplitVolumePath(filePath)
	if ok && tspath.GetRootLength(filePath) > len(volume) && filePath[:len(volume)] != volume {
		return volume + path
	}
	return filePath
}
