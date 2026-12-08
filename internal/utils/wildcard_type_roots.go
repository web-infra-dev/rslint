package utils

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/packagejson"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

var errReadOnlyWildcardSnapshotFS = errors.New("wildcard type roots snapshot fs is read-only")

// wrapWildcardTypeRootsHost wraps host for wildcard `types` (`"*"`) builds:
//   - Always sorts and deduplicates each effective typeRoot's directory listing
//     in JS UTF-16 code-unit order (matching TypeScript 6.0 across osvfs and
//     OverlayVFS, and staying active even if a caller later reuses program.Host()
//     directly).
//   - While compiler.NewProgram runs, records the observed typeRoot existence,
//     sorted directory names, and `"typings": null` flags with zero extra
//     filesystem calls and zero extra JSON decodes on normal manifests.
//
// Calling the returned takeSnapshot function detaches the recorder and returns
// a purely in-memory read-only vfs.FS for lintprogram.AttachWildcardTypeRootsFS.
func wrapWildcardTypeRootsHost(config *tsoptions.ParsedCommandLine, host compiler.CompilerHost) (compiler.CompilerHost, func() vfs.FS) {
	if config == nil || len(config.FileNames()) == 0 || host == nil {
		return host, nil
	}
	opts := config.CompilerOptions()
	if opts == nil || !opts.UsesWildcardTypes() {
		return host, nil
	}
	baseHost := unwrapWildcardTypeRootsHost(host)
	origFS := baseHost.FS()
	if origFS == nil {
		return host, nil
	}
	currDir := baseHost.GetCurrentDirectory()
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
	rec := &wildcardTypeRootRecorder{
		dirExists:  make(map[tspath.Path]bool, len(rootSet)),
		dirEntries: make(map[tspath.Path][]string, len(rootSet)),
	}
	wfs := &wildcardTypeRootFS{
		FS:            origFS,
		currDir:       currDir,
		caseSensitive: caseSensitive,
		rootSet:       rootSet,
	}
	wfs.rec.Store(rec)
	wrapped := &wildcardTypeRootHost{
		CompilerHost: baseHost,
		fs:           wfs,
	}
	takeSnapshot := func() vfs.FS {
		r := wfs.rec.Swap(nil)
		if r == nil {
			return nil
		}
		return r.freeze(currDir, caseSensitive)
	}
	return wrapped, takeSnapshot
}

func unwrapWildcardTypeRootsHost(host compiler.CompilerHost) compiler.CompilerHost {
	for {
		w, ok := host.(*wildcardTypeRootHost)
		if !ok {
			return host
		}
		host = w.CompilerHost
	}
}

// UpdateProgram runs p.UpdateProgram while keeping wildcard typeRoot UTF-16
// sorting and per-Program frozen typeRoot snapshots intact across both reused
// graphs and full rebuilds.
func UpdateProgram(
	p *compiler.Program,
	changedFilePath tspath.Path,
	newHost compiler.CompilerHost,
	createCheckerPool func(*compiler.Program) compiler.CheckerPool,
) (*compiler.Program, *ast.SourceFile, bool) {
	if p == nil {
		return nil, nil, false
	}
	wrappedHost, takeSnapshot := wrapWildcardTypeRootsHost(p.CommandLine(), newHost)
	updated, newFile, reused := p.UpdateProgram(changedFilePath, wrappedHost, createCheckerPool)
	if takeSnapshot != nil {
		snap := takeSnapshot()
		if updated != nil {
			if reused {
				lintprogram.CopyWildcardTypeRootsFS(p, updated)
			} else {
				lintprogram.AttachWildcardTypeRootsFS(updated, snap)
			}
		}
	}
	return updated, newFile, reused
}

type wildcardTypeRootHost struct {
	compiler.CompilerHost
	fs *wildcardTypeRootFS
}

func (h *wildcardTypeRootHost) FS() vfs.FS { return h.fs }

type wildcardTypeRootRecorder struct {
	mu             sync.Mutex
	dirExists      map[tspath.Path]bool
	dirEntries     map[tspath.Path][]string
	pkgTypingsNull map[tspath.Path]bool
}

func (r *wildcardTypeRootRecorder) freeze(currDir string, caseSensitive bool) *frozenWildcardTypeRootFS {
	r.mu.Lock()
	defer r.mu.Unlock()
	var nullPackages map[tspath.Path]bool
	for p, isNull := range r.pkgTypingsNull {
		if !isNull {
			continue
		}
		if nullPackages == nil {
			nullPackages = make(map[tspath.Path]bool)
		}
		nullPackages[p] = true
	}
	return &frozenWildcardTypeRootFS{
		currDir:        currDir,
		caseSensitive:  caseSensitive,
		dirExists:      r.dirExists,
		dirEntries:     r.dirEntries,
		pkgTypingsNull: nullPackages,
	}
}

type wildcardTypeRootFS struct {
	vfs.FS
	currDir       string
	caseSensitive bool
	rootSet       map[tspath.Path]bool
	rec           atomic.Pointer[wildcardTypeRootRecorder]
}

func (f *wildcardTypeRootFS) ReadSourceBOM(path string) (bool, error) {
	return ReadSourceBOM(f.FS, path)
}

func (f *wildcardTypeRootFS) toPath(path string) tspath.Path {
	return tspath.ToPath(path, f.currDir, f.caseSensitive)
}

func (f *wildcardTypeRootFS) isTypeRootPackageJSON(path string) (tspath.Path, bool) {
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

func (f *wildcardTypeRootFS) DirectoryExists(path string) bool {
	exists := f.FS.DirectoryExists(path)
	rec := f.rec.Load()
	if rec == nil {
		return exists
	}
	p := f.toPath(tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(path)))
	if !f.rootSet[p] {
		return exists
	}
	rec.mu.Lock()
	if _, recorded := rec.dirExists[p]; !recorded {
		rec.dirExists[p] = exists
	}
	rec.mu.Unlock()
	return exists
}

func (f *wildcardTypeRootFS) GetAccessibleEntries(dir string) vfs.Entries {
	entries := f.FS.GetAccessibleEntries(dir)
	p := f.toPath(tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(dir)))
	if !f.rootSet[p] {
		return entries
	}
	var sortedDirs []string
	if len(entries.Directories) > 0 {
		sortedDirs = slices.Clone(entries.Directories)
		slices.SortFunc(sortedDirs, ecmascript.CompareStrings)
		sortedDirs = slices.Compact(sortedDirs)
	}
	if rec := f.rec.Load(); rec != nil {
		rec.mu.Lock()
		if _, recorded := rec.dirEntries[p]; !recorded {
			rec.dirEntries[p] = sortedDirs
		}
		rec.mu.Unlock()
	}
	return vfs.Entries{
		Files:       entries.Files,
		Directories: sortedDirs,
	}
}

func (f *wildcardTypeRootFS) ReadFile(path string) (string, bool) {
	content, ok := f.FS.ReadFile(path)
	rec := f.rec.Load()
	if rec == nil || !ok {
		return content, ok
	}
	// JSON keyword `null` cannot be escaped, so only manifests containing both
	// "null" and ("typings" or a unicode escape) can ever have `"typings": null`.
	if !strings.Contains(content, "null") || (!strings.Contains(content, "typings") && !strings.Contains(content, `\u`)) {
		return content, ok
	}
	pkgPath, track := f.isTypeRootPackageJSON(path)
	if !track {
		return content, ok
	}
	rec.mu.Lock()
	_, recorded := rec.pkgTypingsNull[pkgPath]
	rec.mu.Unlock()
	if recorded {
		return content, ok
	}
	parsed, _ := packagejson.Parse([]byte(content))
	rec.mu.Lock()
	if rec.pkgTypingsNull == nil {
		rec.pkgTypingsNull = make(map[tspath.Path]bool)
	}
	if _, exists := rec.pkgTypingsNull[pkgPath]; !exists {
		rec.pkgTypingsNull[pkgPath] = parsed.Typings.Null
	}
	rec.mu.Unlock()
	return content, ok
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
