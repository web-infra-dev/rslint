package exactcase

import (
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/singleflight"
)

type exactCaseDirEntries struct {
	files       []string
	directories []string
}

func loadExactCaseDirEntries(fsys vfs.FS, rootedDir tspath.RootedDirectoryPath) *exactCaseDirEntries {
	entries := fsys.GetAccessibleEntries(rootedDir)
	files := entries.Files
	if !slices.IsSorted(files) {
		files = slices.Clone(files)
		slices.Sort(files)
	}
	dirs := entries.Directories
	if !slices.IsSorted(dirs) {
		dirs = slices.Clone(dirs)
		slices.Sort(dirs)
	}
	return &exactCaseDirEntries{
		files:       files,
		directories: dirs,
	}
}

func (e *exactCaseDirEntries) contains(name string) bool {
	if _, ok := slices.BinarySearch(e.files, name); ok {
		return true
	}
	_, ok := slices.BinarySearch(e.directories, name)
	return ok
}

type exactCasePrefixKey struct {
	dir    string
	cwd    string
	strict bool
}

// ExactCaseVerifier checks whether filesystem paths match the exact entry
// casing reported by a vfs.FS. It caches sorted per-directory entry lists for
// O(log E) membership checks and recursively memoizes verified parent directory
// prefixes so sibling files and nested subdirectories share ancestor checks.
//
// It retains no vfs.FS, Program, or AST references and is safe for concurrent
// use across goroutines within one immutable filesystem generation.
type ExactCaseVerifier struct {
	dirs     singleflight.Map[string, *exactCaseDirEntries]
	prefixes singleflight.Map[exactCasePrefixKey, bool]
}

// NewExactCaseVerifier constructs an empty ExactCaseVerifier.
func NewExactCaseVerifier() *ExactCaseVerifier {
	return &ExactCaseVerifier{}
}

// HasExactCase reports whether path's segments match the exact entry names in
// fsys. When strict is false, checking stops once an ancestor matches cwd
// case-insensitively (using JavaScript lowercasing semantics).
func (v *ExactCaseVerifier) HasExactCase(fsys vfs.FS, path, cwd string, strict bool) bool {
	if path == "" {
		return true
	}
	if !strict && ecmascript.EqualsWhenLowercased(path, cwd) {
		return true
	}
	directory := tspath.GetDirectoryPath(path)
	if directory == path || directory == "" {
		return true
	}
	if fsys == nil {
		return false
	}
	rootedDir, ok := rootedDirectoryPath(directory)
	if !ok {
		return false
	}
	if v == nil {
		var local ExactCaseVerifier
		return local.HasExactCase(fsys, path, cwd, strict)
	}
	name := tspath.GetBaseFileName(path)
	detachedDir := false
	entry, ok := v.dirs.Load(directory)
	if !ok {
		directory = strings.Clone(directory)
		detachedDir = true
		entry = v.getOrLoadDirEntries(fsys, directory, rootedDir)
	}
	if !entry.contains(name) {
		return false
	}
	cacheCwd := ""
	if !strict {
		cacheCwd = cwd
	}
	return v.hasExactCaseDir(fsys, directory, cacheCwd, strict, detachedDir, false)
}

// getOrLoadDirEntries expects directory to be already detached from any caller
// AST buffer so recursive ancestor keys share one backing string.
func (v *ExactCaseVerifier) getOrLoadDirEntries(fsys vfs.FS, directory string, rootedDir tspath.RootedDirectoryPath) *exactCaseDirEntries {
	return v.dirs.Get(directory, func() *exactCaseDirEntries {
		return loadExactCaseDirEntries(fsys, rootedDir)
	})
}

func (v *ExactCaseVerifier) hasExactCaseDir(fsys vfs.FS, dir, cacheCwd string, strict, detachedDir, detachedCwd bool) bool {
	if dir == "" {
		return true
	}
	if !strict && ecmascript.EqualsWhenLowercased(dir, cacheCwd) {
		return true
	}
	parent := tspath.GetDirectoryPath(dir)
	if parent == dir || parent == "" {
		return true
	}
	key := exactCasePrefixKey{dir: dir, cwd: cacheCwd, strict: strict}
	if valid, ok := v.prefixes.Load(key); ok {
		return valid
	}
	if !detachedDir {
		dir = strings.Clone(dir)
		parent = tspath.GetDirectoryPath(dir)
		detachedDir = true
	}
	if !detachedCwd && cacheCwd != "" {
		cacheCwd = strings.Clone(cacheCwd)
		detachedCwd = true
	}
	clonedKey := exactCasePrefixKey{
		dir:    dir,
		cwd:    cacheCwd,
		strict: strict,
	}
	return v.prefixes.Get(clonedKey, func() bool {
		return v.computeExactCaseDir(fsys, dir, parent, cacheCwd, strict, detachedDir, detachedCwd)
	})
}

func (v *ExactCaseVerifier) computeExactCaseDir(fsys vfs.FS, dir, parent, cacheCwd string, strict, detachedDir, detachedCwd bool) bool {
	rootedParent, ok := rootedDirectoryPath(parent)
	if !ok {
		return false
	}
	if !detachedDir {
		dir = strings.Clone(dir)
		parent = tspath.GetDirectoryPath(dir)
		detachedDir = true
	}
	name := tspath.GetBaseFileName(dir)
	if !v.getOrLoadDirEntries(fsys, parent, rootedParent).contains(name) {
		return false
	}
	return v.hasExactCaseDir(fsys, parent, cacheCwd, strict, detachedDir, detachedCwd)
}

func rootedDirectoryPath(dir string) (tspath.RootedDirectoryPath, bool) {
	if rooted, ok := tspath.TryRootedPathFromAbsolute(dir); ok {
		return tspath.RootedDirectoryPathFromPath(rooted), true
	}
	return "", false
}
