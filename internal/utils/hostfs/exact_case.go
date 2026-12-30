package hostfs

import (
	"slices"
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

type exactCaseDirEntries struct {
	once        sync.Once
	files       []string
	directories []string
}

func (e *exactCaseDirEntries) load(fsys vfs.FS, rootedDir tspath.RootedDirectoryPath) {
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
	e.files = files
	e.directories = dirs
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

type exactCasePrefixEntry struct {
	once  sync.Once
	valid bool
}

// ExactCaseVerifier checks whether filesystem paths match the exact entry
// casing reported by a vfs.FS. It caches sorted per-directory entry lists for
// O(log E) membership checks and recursively memoizes verified parent directory
// prefixes so sibling files and nested subdirectories share ancestor checks.
//
// It retains no vfs.FS, Program, or AST references and is safe for concurrent
// use across goroutines within one immutable filesystem generation.
type ExactCaseVerifier struct {
	dirs     sync.Map // string -> *exactCaseDirEntries
	prefixes sync.Map // exactCasePrefixKey -> *exactCasePrefixEntry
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
	rootedDir, ok := RootedDirectoryPath(directory)
	if !ok {
		return false
	}
	if v == nil {
		var local ExactCaseVerifier
		return local.HasExactCase(fsys, path, cwd, strict)
	}
	name := tspath.GetBaseFileName(path)
	detachedDir := false
	entry := v.loadDirEntries(fsys, directory, rootedDir)
	if entry == nil {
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

func (v *ExactCaseVerifier) loadDirEntries(fsys vfs.FS, directory string, rootedDir tspath.RootedDirectoryPath) *exactCaseDirEntries {
	cached, ok := v.dirs.Load(directory)
	if !ok {
		return nil
	}
	entry, _ := cached.(*exactCaseDirEntries)
	entry.once.Do(func() { entry.load(fsys, rootedDir) })
	return entry
}

// getOrLoadDirEntries expects directory to be already detached from any caller
// AST buffer so recursive ancestor keys share one backing string.
func (v *ExactCaseVerifier) getOrLoadDirEntries(fsys vfs.FS, directory string, rootedDir tspath.RootedDirectoryPath) *exactCaseDirEntries {
	if cached, ok := v.dirs.Load(directory); ok {
		entry, _ := cached.(*exactCaseDirEntries)
		entry.once.Do(func() { entry.load(fsys, rootedDir) })
		return entry
	}
	actual, _ := v.dirs.LoadOrStore(directory, &exactCaseDirEntries{})
	entry, _ := actual.(*exactCaseDirEntries)
	entry.once.Do(func() { entry.load(fsys, rootedDir) })
	return entry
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
	if cached, ok := v.prefixes.Load(key); ok {
		entry, _ := cached.(*exactCasePrefixEntry)
		entry.once.Do(func() {
			entry.valid = v.computeExactCaseDir(fsys, dir, parent, cacheCwd, strict, detachedDir, detachedCwd)
		})
		return entry.valid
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
	actual, _ := v.prefixes.LoadOrStore(clonedKey, &exactCasePrefixEntry{})
	entry, _ := actual.(*exactCasePrefixEntry)
	entry.once.Do(func() {
		entry.valid = v.computeExactCaseDir(fsys, dir, parent, cacheCwd, strict, detachedDir, detachedCwd)
	})
	return entry.valid
}

func (v *ExactCaseVerifier) computeExactCaseDir(fsys vfs.FS, dir, parent, cacheCwd string, strict, detachedDir, detachedCwd bool) bool {
	rootedParent, ok := RootedDirectoryPath(parent)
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
