package target

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// isSymlinkLintDirectory reports whether name under directory is a directory
// symlink. The target walker skips directory symlinks (ESLint-compatible
// policy); config's project-glob adapter remains independent because it
// intentionally follows directory aliases with cycle detection.
func isSymlinkLintDirectory(
	fsys vfs.FS,
	directory string,
	name string,
	symlinks map[string]struct{},
	parentRealPath *string,
	useCaseSensitive bool,
) bool {
	if symlinks != nil {
		_, isSymlink := symlinks[name]
		return isSymlink
	}
	if *parentRealPath == "" {
		*parentRealPath = hostfs.VFSRealpath(fsys, directory)
	}
	if *parentRealPath == "" {
		return false
	}
	directoryPath := tspath.CombinePaths(directory, name)
	realPath := hostfs.VFSRealpath(fsys, directoryPath)
	expectedRealPath := tspath.CombinePaths(*parentRealPath, name)
	return realPath != "" && !rslintconfig.PathsEqual(realPath, expectedRealPath, useCaseSensitive)
}

func normalizeWalkPath(filePath string) string {
	return strings.ReplaceAll(tspath.NormalizePath(filePath), "\\", "/")
}
