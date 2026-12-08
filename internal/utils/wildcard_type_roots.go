package utils

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/packagejson"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

var errReadOnlyWildcardSnapshotFS = errors.New("wildcard type roots snapshot fs is read-only")

// wrapWildcardTypeRootsHost wraps host for the duration of compiler.NewProgram
// when compilerOptions.types includes "*". During Program construction it sorts
// and deduplicates each effective typeRoot's directory listing in JS UTF-16
// code-unit order (matching TypeScript 6.0 across osvfs and OverlayVFS) and
// records the observed typeRoot existence, sorted directory names, and
// `"typings": null` package manifests in memory.
//
// Calling the returned freeze function right after compiler.NewProgram returns
// restores host.FS() to the original unwrapped vfs.FS while retaining the
// immutable in-memory snapshot for WildcardTypeDirectiveSnapshotFS.
func wrapWildcardTypeRootsHost(config *tsoptions.ParsedCommandLine, host compiler.CompilerHost) (compiler.CompilerHost, func()) {
	if config == nil || len(config.FileNames()) == 0 || host == nil {
		return host, nil
	}
	opts := config.CompilerOptions()
	if opts == nil || !opts.UsesWildcardTypes() {
		return host, nil
	}
	origFS := host.FS()
	if origFS == nil {
		return host, nil
	}
	currDir := host.GetCurrentDirectory()
	typeRoots, _ := opts.GetEffectiveTypeRoots(currDir)
	if len(typeRoots) == 0 {
		return host, nil
	}
	caseSensitive := origFS.UseCaseSensitiveFileNames()
	rootSet := make(map[tspath.Path]bool, len(typeRoots))
	for _, root := range typeRoots {
		norm := tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(root))
		rootSet[tspath.ToPath(norm, currDir, caseSensitive)] = true
	}
	recFS := &recordingWildcardTypeRootFS{
		FS:            origFS,
		currDir:       currDir,
		caseSensitive: caseSensitive,
		rootSet:       rootSet,
		dirExists:     make(map[tspath.Path]bool, len(rootSet)),
		dirEntries:    make(map[tspath.Path][]string, len(rootSet)),
	}
	wrapped := &wildcardTypeRootHost{
		CompilerHost: host,
		origFS:       origFS,
		recFS:        recFS,
	}
	wrapped.active.Store(true)
	return wrapped, wrapped.freeze
}

type wildcardTypeRootHost struct {
	compiler.CompilerHost
	origFS   vfs.FS
	recFS    *recordingWildcardTypeRootFS
	active   atomic.Bool
	snapshot *frozenWildcardTypeRootFS
}

func (h *wildcardTypeRootHost) FS() vfs.FS {
	if h.active.Load() {
		return h.recFS
	}
	return h.origFS
}

func (h *wildcardTypeRootHost) freeze() {
	h.active.Store(false)
	h.snapshot = h.recFS.freeze()
	h.recFS = nil
}

// WildcardTypeDirectiveSnapshotFS returns the frozen in-memory vfs.FS captured
// while compiler.NewProgram ran module.GetAutomaticTypeDirectiveNames.
func (h *wildcardTypeRootHost) WildcardTypeDirectiveSnapshotFS() vfs.FS {
	if h.snapshot != nil {
		return h.snapshot
	}
	if h.recFS != nil {
		return h.recFS.freeze()
	}
	return nil
}

type recordingWildcardTypeRootFS struct {
	vfs.FS
	currDir       string
	caseSensitive bool
	rootSet       map[tspath.Path]bool

	mu             sync.Mutex
	dirExists      map[tspath.Path]bool
	dirEntries     map[tspath.Path][]string
	pkgTypingsNull map[tspath.Path]bool
}

func (f *recordingWildcardTypeRootFS) toPath(path string) tspath.Path {
	return tspath.ToPath(path, f.currDir, f.caseSensitive)
}

func (f *recordingWildcardTypeRootFS) isTypeRootPackageJSON(path string) (tspath.Path, bool) {
	if !strings.HasSuffix(path, "/package.json") && !strings.HasSuffix(path, `\package.json`) {
		return "", false
	}
	norm := tspath.NormalizePath(path)
	if !strings.HasSuffix(norm, "/package.json") {
		return "", false
	}
	pkgDir := tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(norm))
	parentDir := tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(pkgDir))
	if !f.rootSet[f.toPath(parentDir)] {
		return "", false
	}
	return f.toPath(norm), true
}

func (f *recordingWildcardTypeRootFS) DirectoryExists(path string) bool {
	p := f.toPath(tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(path)))
	if !f.rootSet[p] {
		return f.FS.DirectoryExists(path)
	}
	exists := f.FS.DirectoryExists(path)
	f.mu.Lock()
	if _, recorded := f.dirExists[p]; !recorded {
		f.dirExists[p] = exists
	}
	f.mu.Unlock()
	return exists
}

func (f *recordingWildcardTypeRootFS) GetAccessibleEntries(dir string) vfs.Entries {
	p := f.toPath(tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(dir)))
	if !f.rootSet[p] {
		return f.FS.GetAccessibleEntries(dir)
	}
	entries := f.FS.GetAccessibleEntries(dir)
	var sortedDirs []string
	if len(entries.Directories) > 0 {
		sortedDirs = slices.Clone(entries.Directories)
		slices.SortFunc(sortedDirs, ecmascript.CompareStrings)
		sortedDirs = slices.Compact(sortedDirs)
	}
	f.mu.Lock()
	if _, recorded := f.dirEntries[p]; !recorded {
		f.dirEntries[p] = sortedDirs
	}
	f.mu.Unlock()
	return vfs.Entries{
		Files:       entries.Files,
		Directories: sortedDirs,
	}
}

func (f *recordingWildcardTypeRootFS) ReadFile(path string) (string, bool) {
	pkgPath, track := f.isTypeRootPackageJSON(path)
	content, ok := f.FS.ReadFile(path)
	if !track || !ok {
		return content, ok
	}
	typingsNull := false
	if strings.Contains(content, "typings") || strings.Contains(content, `\u`) {
		parsed, _ := packagejson.Parse([]byte(content))
		typingsNull = parsed.Typings.Null
	}
	f.mu.Lock()
	if f.pkgTypingsNull == nil {
		f.pkgTypingsNull = make(map[tspath.Path]bool)
	}
	if _, recorded := f.pkgTypingsNull[pkgPath]; !recorded {
		f.pkgTypingsNull[pkgPath] = typingsNull
	}
	f.mu.Unlock()
	return content, ok
}

func (f *recordingWildcardTypeRootFS) freeze() *frozenWildcardTypeRootFS {
	f.mu.Lock()
	defer f.mu.Unlock()
	var nullPackages map[tspath.Path]bool
	for p, isNull := range f.pkgTypingsNull {
		if !isNull {
			continue
		}
		if nullPackages == nil {
			nullPackages = make(map[tspath.Path]bool)
		}
		nullPackages[p] = true
	}
	return &frozenWildcardTypeRootFS{
		currDir:        f.currDir,
		caseSensitive:  f.caseSensitive,
		dirExists:      f.dirExists,
		dirEntries:     f.dirEntries,
		pkgTypingsNull: nullPackages,
	}
}

// frozenWildcardTypeRootFS is a purely in-memory, read-only vfs.FS supplying
// the exact typeRoot directory listings and `"typings": null` flags observed
// during compiler.NewProgram without retaining any reference to the live FS.
type frozenWildcardTypeRootFS struct {
	currDir        string
	caseSensitive  bool
	dirExists      map[tspath.Path]bool
	dirEntries     map[tspath.Path][]string
	pkgTypingsNull map[tspath.Path]bool
}

func (s *frozenWildcardTypeRootFS) toPath(path string) tspath.Path {
	return tspath.ToPath(path, s.currDir, s.caseSensitive)
}

func (s *frozenWildcardTypeRootFS) UseCaseSensitiveFileNames() bool { return s.caseSensitive }
func (s *frozenWildcardTypeRootFS) FileExists(path string) bool {
	if len(s.pkgTypingsNull) == 0 {
		return false
	}
	return s.pkgTypingsNull[s.toPath(path)]
}
func (s *frozenWildcardTypeRootFS) ReadFile(path string) (string, bool) {
	if len(s.pkgTypingsNull) > 0 && s.pkgTypingsNull[s.toPath(path)] {
		return `{"typings":null}`, true
	}
	return "", false
}
func (s *frozenWildcardTypeRootFS) WriteFile(string, string) error {
	return errReadOnlyWildcardSnapshotFS
}
func (s *frozenWildcardTypeRootFS) AppendFile(string, string) error {
	return errReadOnlyWildcardSnapshotFS
}
func (s *frozenWildcardTypeRootFS) Remove(string) error { return errReadOnlyWildcardSnapshotFS }
func (s *frozenWildcardTypeRootFS) Chtimes(string, time.Time, time.Time) error {
	return errReadOnlyWildcardSnapshotFS
}
func (s *frozenWildcardTypeRootFS) DirectoryExists(path string) bool {
	return s.dirExists[s.toPath(tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(path)))]
}
func (s *frozenWildcardTypeRootFS) GetAccessibleEntries(dir string) vfs.Entries {
	dirs := s.dirEntries[s.toPath(tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(dir)))]
	if len(dirs) == 0 {
		return vfs.Entries{}
	}
	return vfs.Entries{Directories: dirs}
}
func (s *frozenWildcardTypeRootFS) Stat(string) vfs.FileInfo              { return nil }
func (s *frozenWildcardTypeRootFS) WalkDir(string, vfs.WalkDirFunc) error { return nil }
func (s *frozenWildcardTypeRootFS) Realpath(path string) string           { return path }
