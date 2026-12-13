package hostfs

import (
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
