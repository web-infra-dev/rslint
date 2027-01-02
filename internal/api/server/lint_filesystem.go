package server

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/program/loader"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

type canonicalPathVFS struct {
	vfs.FS
	canonicalPaths map[string]string
}

var (
	_ hostfs.AccessibleDirectoryEntriesFS       = (*canonicalPathVFS)(nil)
	_ hostfs.CachedAccessibleDirectoryEntriesFS = (*canonicalPathVFS)(nil)
	_ hostfs.OverlayProbeFS                     = (*canonicalPathVFS)(nil)
)

func (fs *canonicalPathVFS) ProbeOverlay(probe hostfs.OverlayProbe) bool {
	return fs != nil && probe.Has(fs.FS)
}

func (fs *canonicalPathVFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) hostfs.AccessibleDirectoryEntries {
	if fs == nil || fs.FS == nil {
		return hostfs.AccessibleDirectoryEntries{}
	}
	return hostfs.GetAccessibleEntriesWithCompleteness(fs.FS, path)
}

func (fs *canonicalPathVFS) CachedAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath, probe hostfs.CachedDirectoryEntriesProbe) (hostfs.AccessibleDirectoryEntries, bool) {
	if fs == nil {
		return hostfs.AccessibleDirectoryEntries{}, false
	}
	return probe.Lookup(fs.FS, path)
}

func (fs *canonicalPathVFS) HasCachedMetadata() bool {
	return hostfs.HasCachedMetadata(fs.FS)
}

func (fs *canonicalPathVFS) NextSourceFS() vfs.FS {
	return &canonicalPathVFS{FS: hostfs.NextSourceFS(fs.FS), canonicalPaths: fs.canonicalPaths}
}

func (fs *canonicalPathVFS) InvalidateSourceFS(timestampsOnly bool) {
	hostfs.InvalidateSourceFS(fs.FS, timestampsOnly)
}

func (fs *canonicalPathVFS) Realpath(filePath tspath.RootedPath) tspath.RootedPath {
	if canonicalPath := fs.canonicalPaths[rslintconfig.ExactPathID(filePath.AsString())]; canonicalPath != "" {
		if rooted, ok := tspath.TryRootedPathFromNormalized(canonicalPath); ok {
			return rooted
		}
		if rooted, ok := tspath.TryRootedPathFromAbsolute(canonicalPath); ok {
			return rooted
		}
		return tspath.RootedPath(canonicalPath)
	}
	return fs.FS.Realpath(filePath)
}

// ReadSourceBOM forwards to the wrapped VFS. Embedding vfs.FS promotes only
// that interface's methods, so this layer has to pass [utils.BOMSource]
// through by hand or every overlay identity below it becomes invisible.
func (fs *canonicalPathVFS) ReadSourceBOM(filePath string) (bool, error) {
	return utils.ReadSourceBOM(fs.FS, filePath)
}

// addEquivalentFileContentPaths projects existing direct entries in
// fileContents onto their canonical and symlinked-configDirectory equivalents
// without overwriting any direct entry, violating frozen canonicalPaths, or
// depending on Go map iteration order.
func addEquivalentFileContentPaths(
	fileContents map[string]string,
	configDirectory string,
	currentDirectory string,
	fs vfs.FS,
	canonicalPaths map[string]string,
) {
	addEquivalentFileContentPathsWithIndex(fileContents, configDirectory, currentDirectory, fs, canonicalPaths, false, false, nil)
}

func addEquivalentFileContentPathsWithIndex(
	fileContents map[string]string,
	configDirectory string,
	currentDirectory string,
	fs vfs.FS,
	canonicalPaths map[string]string,
	distinctCanonicalKnown bool,
	distinctCanonical bool,
	onAlias func(sourcePath string, alias string),
) {
	if len(fileContents) == 0 || fs == nil {
		return
	}

	type fileContentEntry struct {
		path    string
		content string
	}
	entries := make([]fileContentEntry, 0, len(fileContents))
	for filePath, content := range fileContents {
		entries = append(entries, fileContentEntry{path: filePath, content: content})
	}
	slices.SortFunc(entries, func(a, b fileContentEntry) int {
		return cmp.Compare(a.path, b.path)
	})

	_ = currentDirectory
	mapDirectoryPath := func(fromDir string, toDir string, filePath string) string {
		if fromDir == "" || toDir == "" || !tspath.ContainsPath(fromDir, filePath, tspath.CaseSensitive) {
			return ""
		}
		relativePath := tspath.GetRelativePathFromDirectory(fromDir, filePath, tspath.CaseSensitive)
		if relativePath == "" {
			return ""
		}
		return tspath.ResolvePath(toDir, relativePath)
	}

	realConfigDirectory := hostfs.VFSRealpath(fs, configDirectory)
	if realConfigDirectory != "" {
		realConfigDirectory = tspath.NormalizePath(realConfigDirectory)
	}
	hasSymlinkedConfigDir := realConfigDirectory != "" &&
		tspath.ComparePaths(configDirectory, realConfigDirectory, tspath.CaseSensitive) != 0
	var directPaths map[string]struct{}
	if hasSymlinkedConfigDir {
		directPaths = make(map[string]struct{}, len(entries))
		for _, entry := range entries {
			directPaths[rslintconfig.ExactPathID(entry.path)] = struct{}{}
		}
	}

	frozenCanonicalFor := func(path string) string {
		if len(canonicalPaths) == 0 || path == "" {
			return ""
		}
		if c := canonicalPaths[rslintconfig.ExactPathID(path)]; c != "" {
			return c
		}
		if hasSymlinkedConfigDir {
			if alt := mapDirectoryPath(realConfigDirectory, configDirectory, path); alt != "" {
				if c := canonicalPaths[rslintconfig.ExactPathID(alt)]; c != "" {
					return c
				}
			}
			if alt := mapDirectoryPath(configDirectory, realConfigDirectory, path); alt != "" {
				if c := canonicalPaths[rslintconfig.ExactPathID(alt)]; c != "" {
					return c
				}
			}
		}
		return ""
	}

	needHintLookup := false
	if len(canonicalPaths) > 0 {
		if distinctCanonicalKnown {
			needHintLookup = distinctCanonical
		} else if len(canonicalPaths) < len(entries) {
			for pathID, canonical := range canonicalPaths {
				if pathID != canonical {
					needHintLookup = true
					break
				}
			}
		} else {
			needHintLookup = true
		}
	}

	addAlias := func(sourcePath string, alias string, entryCanonical string, content string) {
		if alias == "" {
			return
		}
		if _, _, exists := (&hostfs.OverlayVFS{VirtualFiles: fileContents}).ResolveDirectVirtualFile(alias); exists {
			return
		}
		// Never project a generated overlay alias onto a path whose frozen
		// canonical identity points to a different physical file (e.g. a
		// symlink redirected on disk or overlapping canonicalFiles).
		if frozenCanonical := frozenCanonicalFor(alias); frozenCanonical != "" &&
			entryCanonical != "" &&
			rslintconfig.ExactPathID(frozenCanonical) != rslintconfig.ExactPathID(entryCanonical) {
			return
		}
		fileContents[alias] = content
		if onAlias != nil {
			onAlias(sourcePath, alias)
		}
	}

	type deferredCanonicalAlias struct {
		sourcePath     string
		content        string
		hintCanonical  string
		entryCanonical string
		forwardAlias   string
	}
	var deferred []deferredCanonicalAlias

	for _, entry := range entries {
		// Overlay sources and lint targets share physical ancestry even when
		// several parent directories have not been created.
		identity := rslintconfig.FreezeFileIdentity(entry.path, fs)
		forwardAlias := ""
		if hasSymlinkedConfigDir {
			forwardAlias = mapDirectoryPath(configDirectory, realConfigDirectory, entry.path)
		}
		hintCanonical := ""
		if len(canonicalPaths) > 0 && (needHintLookup || identity.CanonicalPath != entry.path) {
			hintCanonical = canonicalPaths[rslintconfig.ExactPathID(entry.path)]
		}
		entryCanonical := hintCanonical
		if entryCanonical == "" {
			entryCanonical = identity.CanonicalPath
		}
		parentAlias := ""
		if identity.CanonicalPath != entry.path {
			candidate := tspath.CombinePaths(identity.CanonicalParentPath, tspath.GetBaseFileName(entry.path))
			if candidate != entry.path && (hintCanonical == "" || rslintconfig.ExactPathID(candidate) == rslintconfig.ExactPathID(hintCanonical)) {
				parentAlias = candidate
				addAlias(entry.path, parentAlias, entryCanonical, entry.content)
			}
		}
		if hasSymlinkedConfigDir {
			addAlias(entry.path, forwardAlias, entryCanonical, entry.content)
			addAlias(entry.path, mapDirectoryPath(realConfigDirectory, configDirectory, entry.path), entryCanonical, entry.content)
			// Nested directory symlinks under a symlinked configDirectory resolve
			// their canonical parent in Pass 1; project that directory alias back
			// into configDirectory so directory enumeration (e.g. tsconfig include
			// globs) sees unsaved files through their physical directory name.
			if parentAlias != "" && parentAlias != forwardAlias {
				if _, hasDirect := directPaths[rslintconfig.ExactPathID(parentAlias)]; !hasDirect {
					addAlias(entry.path, mapDirectoryPath(realConfigDirectory, configDirectory, parentAlias), entryCanonical, entry.content)
				}
			}
		}
		// Defer leaf-symlink and frozen-canonical projections until every
		// directory-level alias has claimed its own canonical path, without
		// allocating a deferred slice when paths resolve to themselves.
		if entryCanonical != "" &&
			entryCanonical != entry.path &&
			entryCanonical != parentAlias &&
			entryCanonical != forwardAlias {
			deferred = append(deferred, deferredCanonicalAlias{
				sourcePath:     entry.path,
				content:        entry.content,
				hintCanonical:  hintCanonical,
				entryCanonical: entryCanonical,
				forwardAlias:   forwardAlias,
			})
		}
	}

	for _, entry := range deferred {
		if entry.hintCanonical != "" {
			// When canonicalPaths froze this entry's canonical path, alias only
			// to that frozen identity instead of a live symlink target that may
			// have moved on disk.
			addAlias(entry.sourcePath, entry.hintCanonical, entry.entryCanonical, entry.content)
		} else {
			addAlias(entry.sourcePath, entry.entryCanonical, entry.entryCanonical, entry.content)
		}
		// Project leaf/inner symlinks' canonical paths back into configDirectory
		// unless entryCanonical already has its own direct request entry.
		if hasSymlinkedConfigDir &&
			entry.entryCanonical != "" &&
			entry.entryCanonical != entry.sourcePath &&
			entry.entryCanonical != entry.forwardAlias {
			if _, hasDirect := directPaths[rslintconfig.ExactPathID(entry.entryCanonical)]; !hasDirect {
				addAlias(entry.sourcePath, mapDirectoryPath(realConfigDirectory, configDirectory, entry.entryCanonical), entry.entryCanonical, entry.content)
			}
		}
	}
}

// buildProtectedCanonical snapshots each selected target's frozen canonical
// path so autofix rebuilds never overwrite a distinct target's canonical slot.
// It also reports whether any entry maps to a path distinct from its exact key.
func buildProtectedCanonical(
	selectedFiles []target.File,
	canonicalPaths map[string]string,
) (map[string]string, bool) {
	protectedCanonical := maps.Clone(canonicalPaths)
	hasDistinct := false
	for pathID, canonical := range protectedCanonical {
		if pathID != canonical {
			hasDistinct = true
			break
		}
	}
	for _, selected := range selectedFiles {
		pathID := rslintconfig.ExactPathID(selected.Path)
		canonical := selected.CanonicalPath
		if canonical == "" {
			canonical = canonicalPaths[pathID]
		}
		if canonical == "" {
			canonical = selected.Path
		}
		if protectedCanonical == nil {
			protectedCanonical = make(map[string]string, len(selectedFiles))
		}
		if protectedCanonical[pathID] == "" {
			protectedCanonical[pathID] = canonical
			if pathID != canonical {
				hasDistinct = true
			}
		}
	}
	return protectedCanonical, hasDistinct
}

// programOverlay holds the reconciled Program-layer overlay map together with
// the frozen canonical target map and (for autofix requests only) exact
// Round-1 buffer provenance:
//   - suppliedBy[alias] = root direct entry whose text populated alias
//   - derivedFrom[origin] = promoted/aliased paths populated from origin
//
// Recording exact provenance during construction lets autofix rebuilds update
// only the paths that actually supplied an edited source (plus Round-1's bound
// Program sourcePaths) without disk reads, text comparisons, or O(N) scans.
type programOverlay struct {
	files                         map[string]string
	protectedCanonical            map[string]string
	hasDistinctProtectedCanonical bool
	suppliedBy                    map[string]string
	derivedFrom                   map[string][]string
	readTracker                   *trackingOverlayVFS
	depsIndexed                   bool
	depsByCanonical               map[string][]string
}

// trackingOverlayVFS wraps the Round-1 OverlayVFS for autofix requests and
// records the exact VirtualFiles keys actually read via ReadFile (whether
// directly or through Realpath fallback). Disk misses never acquire the lock or
// allocate, eliminating any post-load traversal over Program.SourceFiles().
type trackingOverlayVFS struct {
	*hostfs.OverlayVFS
	baseFS   vfs.FS
	mu       sync.Mutex
	readKeys map[string]struct{}
}

func newTrackingOverlayVFS(overlayFS *hostfs.OverlayVFS, baseFS vfs.FS) *trackingOverlayVFS {
	return &trackingOverlayVFS{
		OverlayVFS: overlayFS.Snapshot(),
		baseFS:     baseFS,
	}
}

// The embedded overlay only knows how to renew its own files. A new
// request view must keep tracking reads without sharing the previous log.
func (f *trackingOverlayVFS) NextSourceFS() vfs.FS {
	base := hostfs.NextSourceFS(f.baseFS)
	return newTrackingOverlayVFS(hostfs.NewTypedOverlayVFS(base, f.VirtualFiles), base)
}

// Tracking observes which virtual keys were read without changing their bytes.
func (f *trackingOverlayVFS) SourceSnapshotFS() vfs.FS { return f.OverlayVFS }

func (f *trackingOverlayVFS) recordReadKey(key string) {
	if f == nil || key == "" {
		return
	}
	f.mu.Lock()
	if f.readKeys == nil {
		f.readKeys = make(map[string]struct{})
	}
	f.readKeys[key] = struct{}{}
	f.mu.Unlock()
}

func (f *trackingOverlayVFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	if key, src, ok := f.ResolveVirtualFile(path.AsString()); ok {
		f.recordReadKey(key)
		return strings.TrimPrefix(src, utils.BOM), true
	}
	return f.baseFS.ReadFile(path)
}

func (f *trackingOverlayVFS) snapshotReadKeys() []string {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.readKeys) == 0 {
		return nil
	}
	keys := make([]string, 0, len(f.readKeys))
	for key := range f.readKeys {
		keys = append(keys, key)
	}
	return keys
}

type selectedDirectBuffer struct {
	path    string
	content string
}

func lookupDirectFileContent(directFileContents map[string]string, filePath string) (string, string, bool) {
	if len(directFileContents) == 0 || filePath == "" {
		return "", "", false
	}
	return (&hostfs.OverlayVFS{VirtualFiles: directFileContents}).ResolveDirectVirtualFile(filePath)
}

func isSelectedDirectTarget(
	selectedDirect *map[string]struct{},
	selectedFiles []target.File,
	directFileContents map[string]string,
	pathID string,
) bool {
	if *selectedDirect == nil {
		set := make(map[string]struct{}, min(len(selectedFiles), len(directFileContents)))
		for _, selected := range selectedFiles {
			if _, _, ok := lookupDirectFileContent(directFileContents, selected.Path); ok {
				set[rslintconfig.ExactPathID(selected.Path)] = struct{}{}
			}
		}
		*selectedDirect = set
	}
	_, ok := (*selectedDirect)[pathID]
	return ok
}

// findMismatchedProgramTargets finds bound source paths within one Program
// whose loaded text came from a competing sibling alias rather than the bound
// selected target's direct buffer, keeping reconciliation strictly scoped to
// that single Program without pre-load conflict heuristics or shared-overlay
// mutation. Callers may pass a shared selectedDirect pointer so membership is
// computed at most once across all Programs in a binding.
func findMismatchedProgramTargets(
	binding loader.LoadResult,
	programIndex int,
	directFileContents map[string]string,
	selectedFiles []target.File,
	selectedDirect *map[string]struct{},
	protectedCanonical map[string]string,
	sessionFS vfs.FS,
	allowOverrideDirectSource bool,
) map[string]selectedDirectBuffer {
	if len(directFileContents) == 0 ||
		programIndex >= len(binding.Programs) ||
		programIndex >= len(binding.TargetsByProgram) ||
		binding.Programs[programIndex] == nil {
		return nil
	}
	program := binding.Programs[programIndex]
	var localSelectedDirect map[string]struct{}
	if selectedDirect == nil {
		selectedDirect = &localSelectedDirect
	}
	var mismatches map[string]selectedDirectBuffer
	for _, sourcePath := range binding.TargetsByProgram[programIndex] {
		lintTarget, ok := binding.LintTargetBySourcePath[sourcePath]
		if !ok {
			lintTarget, ok = target.LookupSourceTarget(binding.LintTargetBySourcePath, sourcePath, sessionFS)
		}
		if !ok || lintTarget.Path == sourcePath {
			continue
		}
		normSource := tspath.NormalizePath(sourcePath)
		normTarget := tspath.NormalizePath(lintTarget.Path)
		sourceID := rslintconfig.ExactPathID(normSource)
		targetID := rslintconfig.ExactPathID(normTarget)
		if targetID == sourceID {
			continue
		}
		_, targetContent, hasTargetBuf := lookupDirectFileContent(directFileContents, normTarget)
		if !hasTargetBuf {
			continue
		}
		// In Patterns mode, respect an explicit caller buffer supplied
		// directly at the Program's own sourcePath (e.g. dual-overlay
		// lintFiles merging from `real.ts`). In explicit Files mode
		// (e.g. lintText), override non-target underlays at sourcePath
		// while never overwriting another selected target's own buffer.
		if _, _, directAtSource := lookupDirectFileContent(directFileContents, normSource); directAtSource {
			if !allowOverrideDirectSource || isSelectedDirectTarget(selectedDirect, selectedFiles, directFileContents, sourceID) {
				continue
			}
		}
		sf := program.GetSourceFile(sourcePath)
		if sf == nil {
			continue
		}
		if sf.Text() == strings.TrimPrefix(targetContent, utils.BOM) {
			sourceHasBOM, bomErr := utils.ReadSourceBOM(sessionFS, sourcePath)
			if bomErr == nil && sourceHasBOM == strings.HasPrefix(targetContent, utils.BOM) {
				continue
			}
		}
		targetCanon := protectedCanonical[targetID]
		if targetCanon != "" {
			if frozen := protectedCanonical[sourceID]; frozen != "" &&
				rslintconfig.ExactPathID(frozen) != rslintconfig.ExactPathID(targetCanon) {
				continue
			}
		}
		if mismatches == nil {
			mismatches = make(map[string]selectedDirectBuffer)
		}
		mismatches[normSource] = selectedDirectBuffer{
			path:    normTarget,
			content: targetContent,
		}
	}
	return mismatches
}

// scopedOverrideVFS layers one Program's sparse target-local overrides above
// baseOverlay's VirtualFiles without copying the base overlay map. It wraps
// rawFS (the filesystem directly beneath baseOverlay) so each probe resolves
// Realpath at most once with exact OverlayVFS precedence over the combined
// (overrides over baseOverlay) virtual map, while non-virtual ReadFile misses
// use the snapshot reader captured when this Program was built.
type scopedOverrideVFS struct {
	vfs.FS
	baseOverlay  *hostfs.OverlayVFS
	readTracker  *trackingOverlayVFS
	overrideView hostfs.OverlayVFS

	snapshotMu        sync.RWMutex
	readSnapshot      func(path string) (string, bool)
	retainedSnapshots map[string]string
	fallbackFS        vfs.FS
}

// detachSnapshotReader drops the request-wide snapshot reader once the
// reconciled Program finishes building while keeping snapshots actually read
// for this Program in retainedSnapshots and delegating uncached misses (such as
// shared manifest caches) to fallbackFS.
func (f *scopedOverrideVFS) detachSnapshotReader(fallbackFS vfs.FS) {
	if f == nil {
		return
	}
	f.snapshotMu.Lock()
	f.readSnapshot = nil
	f.fallbackFS = fallbackFS
	f.snapshotMu.Unlock()
}

var (
	_ vfs.FS                              = (*scopedOverrideVFS)(nil)
	_ utils.BOMSource                     = (*scopedOverrideVFS)(nil)
	_ hostfs.AccessibleDirectoryEntriesFS = (*scopedOverrideVFS)(nil)
	_ hostfs.OverlayProbeFS               = (*scopedOverrideVFS)(nil)
)

func (f *scopedOverrideVFS) ProbeOverlay(probe hostfs.OverlayProbe) bool {
	return f != nil && (probe.Has(&f.overrideView) || probe.Has(f.baseOverlay) || probe.Has(f.FS))
}

func newScopedOverrideVFS(
	rawFS vfs.FS,
	baseOverlay *hostfs.OverlayVFS,
	readSnapshot func(path string) (string, bool),
	readTracker *trackingOverlayVFS,
	mismatches map[string]selectedDirectBuffer,
	currentDirect map[string]string,
) *scopedOverrideVFS {
	overrides := make(map[string]string, len(mismatches)*2)
	for sourcePath, targetBuf := range mismatches {
		overrides[sourcePath] = targetBuf.content
	}
	// When a reconciled sourcePath is accessed through a symlinked ancestor
	// directory (not a leaf symlink), update its synthesized physical
	// parentAlias slot unless parentAlias carries its own explicit caller
	// buffer. Leaf symlinks (e.g. alias.ts -> real.ts) never override the
	// backing file's own entry.
	if rawFS != nil {
		useCaseSensitive := rawFS.CaseSensitivity().IsCaseSensitive()
		var parentRealCache map[string]string
		resolveParent := func(parentDir string) string {
			if len(mismatches) <= 1 {
				return hostfs.VFSRealpath(rawFS, parentDir)
			}
			if parentRealCache == nil {
				parentRealCache = make(map[string]string)
			}
			if cached, ok := parentRealCache[parentDir]; ok {
				return cached
			}
			resolved := hostfs.VFSRealpath(rawFS, parentDir)
			parentRealCache[parentDir] = resolved
			return resolved
		}
		addParentAlias := func(sourcePath string, content string) {
			realPath := hostfs.VFSRealpath(rawFS, sourcePath)
			if realPath == "" || realPath == sourcePath {
				return
			}
			parentDir := tspath.GetDirectoryPath(sourcePath)
			if parentDir == "" || parentDir == sourcePath {
				return
			}
			realParent := resolveParent(parentDir)
			if realParent == "" {
				return
			}
			parentAlias := tspath.CombinePaths(realParent, tspath.GetBaseFileName(sourcePath))
			if parentAlias == sourcePath || !rslintconfig.PathsEqual(parentAlias, realPath, useCaseSensitive) {
				return
			}
			if _, exists := overrides[parentAlias]; exists {
				return
			}
			if _, _, hasDirect := lookupDirectFileContent(currentDirect, parentAlias); hasDirect {
				return
			}
			overrides[parentAlias] = content
		}
		if len(mismatches) <= 1 {
			for sourcePath, targetBuf := range mismatches {
				addParentAlias(sourcePath, targetBuf.content)
			}
		} else {
			sourcePaths := make([]string, 0, len(mismatches))
			for sourcePath := range mismatches {
				sourcePaths = append(sourcePaths, sourcePath)
			}
			slices.Sort(sourcePaths)
			for _, sourcePath := range sourcePaths {
				addParentAlias(sourcePath, mismatches[sourcePath].content)
			}
		}
	}
	return &scopedOverrideVFS{
		FS:           rawFS,
		baseOverlay:  baseOverlay,
		readSnapshot: readSnapshot,
		readTracker:  readTracker,
		overrideView: hostfs.OverlayVFS{VirtualFiles: overrides},
	}
}

func (f *scopedOverrideVFS) resolveDirectVirtual(path string) (string, string, bool, bool) {
	if key, src, ok := f.overrideView.ResolveDirectVirtualFile(path); ok {
		return key, src, true, true
	}
	if f.baseOverlay != nil {
		if key, src, ok := f.baseOverlay.ResolveDirectVirtualFile(path); ok {
			return key, src, false, true
		}
	}
	return "", "", false, false
}

func (f *scopedOverrideVFS) resolveRealpathVirtual(path string) (string, string, bool, bool) {
	rooted, ok := tspath.TryRootedPathFromAbsolute(path)
	if !ok {
		return "", "", false, false
	}
	realPath := f.FS.Realpath(rooted).AsString()
	if realPath == "" || realPath == path {
		return "", "", false, false
	}
	return f.resolveDirectVirtual(realPath)
}

func (f *scopedOverrideVFS) hasVirtualFiles() bool {
	return len(f.overrideView.VirtualFiles) > 0 || (f.baseOverlay != nil && len(f.baseOverlay.VirtualFiles) > 0)
}

func (f *scopedOverrideVFS) resolveVirtual(path string) (string, string, bool, bool) {
	if key, src, fromOverride, ok := f.resolveDirectVirtual(path); ok {
		return key, src, fromOverride, true
	}
	if !f.hasVirtualFiles() {
		return "", "", false, false
	}
	return f.resolveRealpathVirtual(path)
}

func (f *scopedOverrideVFS) FileExists(path tspath.RootedFilePath) bool {
	pathStr := path.AsString()
	if _, _, _, ok := f.resolveDirectVirtual(pathStr); ok {
		return true
	}
	if f.FS.FileExists(path) {
		return true
	}
	if !f.hasVirtualFiles() {
		return false
	}
	_, _, _, ok := f.resolveRealpathVirtual(pathStr)
	return ok
}

func (f *scopedOverrideVFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	pathStr := path.AsString()
	if key, src, fromOverride, ok := f.resolveVirtual(pathStr); ok {
		if !fromOverride && f.readTracker != nil {
			f.readTracker.recordReadKey(key)
		}
		return strings.TrimPrefix(src, utils.BOM), true
	}
	f.snapshotMu.RLock()
	if text, ok := f.retainedSnapshots[pathStr]; ok {
		f.snapshotMu.RUnlock()
		return text, true
	}
	reader := f.readSnapshot
	fallbackFS := f.fallbackFS
	f.snapshotMu.RUnlock()
	if reader != nil {
		text, ok := reader(pathStr)
		if ok {
			f.snapshotMu.Lock()
			if f.retainedSnapshots == nil {
				f.retainedSnapshots = make(map[string]string)
			}
			if _, exists := f.retainedSnapshots[pathStr]; !exists {
				f.retainedSnapshots[pathStr] = text
			}
			f.snapshotMu.Unlock()
		}
		return text, ok
	}
	if fallbackFS != nil {
		return fallbackFS.ReadFile(path)
	}
	return f.FS.ReadFile(path)
}

func (f *scopedOverrideVFS) ReadSourceBOM(path string) (bool, error) {
	if _, src, _, ok := f.resolveVirtual(path); ok {
		return strings.HasPrefix(src, utils.BOM), nil
	}
	return utils.ReadSourceBOM(f.FS, path)
}

func (f *scopedOverrideVFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	if f.baseOverlay != nil {
		return f.baseOverlay.DirectoryExists(path)
	}
	return f.FS.DirectoryExists(path)
}

func (f *scopedOverrideVFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	if f.baseOverlay != nil {
		return f.baseOverlay.GetAccessibleEntries(path)
	}
	return f.FS.GetAccessibleEntries(path)
}

func (f *scopedOverrideVFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) hostfs.AccessibleDirectoryEntries {
	if f.baseOverlay != nil {
		return hostfs.GetAccessibleEntriesWithCompleteness(f.baseOverlay, path)
	}
	return hostfs.GetAccessibleEntriesWithCompleteness(f.FS, path)
}

func (f *scopedOverrideVFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	if _, src, _, ok := f.resolveVirtual(path.AsString()); ok {
		return hostfs.NewVirtualFileInfo(path.AsString(), src)
	}
	return f.FS.Stat(path)
}

func (f *scopedOverrideVFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	if _, _, _, ok := f.resolveDirectVirtual(path.AsString()); ok {
		if realPath := f.FS.Realpath(path); realPath != "" {
			return realPath
		}
		return path
	}
	return f.FS.Realpath(path)
}

func (f *scopedOverrideVFS) WriteFile(path tspath.RootedFilePath, data string) error {
	if _, _, _, ok := f.resolveVirtual(path.AsString()); ok {
		panic("not implemented: cannot write to overlay file system")
	}
	return f.FS.WriteFile(path, data)
}

func (f *scopedOverrideVFS) AppendFile(path tspath.RootedFilePath, data string) error {
	if _, _, _, ok := f.resolveVirtual(path.AsString()); ok {
		panic("not implemented: cannot append to overlay file system")
	}
	return f.FS.AppendFile(path, data)
}

func (f *scopedOverrideVFS) Remove(path tspath.RootedPath) error {
	if _, _, _, ok := f.resolveVirtual(path.AsString()); ok {
		panic("not implemented: cannot remove from overlay file system")
	}
	return f.FS.Remove(path)
}

// buildProgramOverlay builds the Program-layer overlay map together with
// frozen canonical target protection and (for autofix requests only) exact
// Round-1 buffer provenance. Directory-level aliases always take precedence
// over leaf-symlink fallbacks so imports and config reads stay consistent.
// When trackAutofix is false, no autofix provenance metadata is allocated.
func buildProgramOverlay(
	directFileContents map[string]string,
	selectedFiles []target.File,
	diskFS vfs.FS,
	configDirectory string,
	currentDirectory string,
	canonicalPaths map[string]string,
	trackAutofix bool,
) programOverlay {
	if len(directFileContents) == 0 {
		return programOverlay{}
	}

	protectedCanonical, hasDistinctProtected := buildProtectedCanonical(selectedFiles, canonicalPaths)

	var suppliedBy map[string]string
	var derivedFrom map[string][]string
	var onAlias func(sourcePath string, alias string)
	if trackAutofix {
		onAlias = func(sourcePath string, derivedPath string) {
			if sourcePath == "" || derivedPath == "" || sourcePath == derivedPath {
				return
			}
			origin := sourcePath
			if root, ok := suppliedBy[sourcePath]; ok {
				origin = root
			}
			if suppliedBy == nil {
				suppliedBy = make(map[string]string)
				derivedFrom = make(map[string][]string)
			}
			suppliedBy[derivedPath] = origin
			derivedFrom[origin] = append(derivedFrom[origin], derivedPath)
		}
	}

	programFiles := make(map[string]string, len(directFileContents)*2)
	maps.Copy(programFiles, directFileContents)

	// Alias against diskFS (without canonicalPathVFS) so a non-frozen symlink
	// redirected on disk resolves to its live target rather than borrowing a
	// different target's frozen canonicalPath, while protectedCanonical still
	// blocks any alias whose canonical target disagrees with a frozen target.
	addEquivalentFileContentPathsWithIndex(
		programFiles,
		configDirectory,
		currentDirectory,
		diskFS,
		protectedCanonical,
		true,
		hasDistinctProtected,
		onAlias,
	)
	return programOverlay{
		files:                         programFiles,
		protectedCanonical:            protectedCanonical,
		hasDistinctProtectedCanonical: hasDistinctProtected,
		suppliedBy:                    suppliedBy,
		derivedFrom:                   derivedFrom,
	}
}

func (o *programOverlay) ensureDepsByCanonical(diskFS vfs.FS, sourceFS vfs.FS) {
	if o.depsIndexed || o.readTracker == nil {
		return
	}
	o.depsIndexed = true
	readKeys := o.readTracker.snapshotReadKeys()
	if len(readKeys) == 0 {
		return
	}
	o.depsByCanonical = make(map[string][]string, len(readKeys))
	addDep := func(canonID string, key string) {
		if canonID == "" {
			return
		}
		o.depsByCanonical[canonID] = append(o.depsByCanonical[canonID], key)
	}
	for _, key := range readKeys {
		canon := o.protectedCanonical[rslintconfig.ExactPathID(key)]
		if canon == "" {
			canon = rslintconfig.FreezeFileIdentity(key, diskFS).CanonicalPath
		}
		canonID := rslintconfig.ExactPathID(canon)
		addDep(canonID, key)
		if !diskFS.CaseSensitivity().IsCaseSensitive() && sourceFS != nil {
			if folded := hostfs.VFSRealpath(sourceFS, canon); folded != "" &&
				rslintconfig.PathsEqual(canon, folded, false) {
				if foldedID := rslintconfig.ExactPathID(folded); foldedID != canonID {
					addDep(foldedID, key)
				}
			}
		}
	}
}

// applyOverrides clones the initial flat overlay and updates only paths changed
// in this autofix round, the Round-1 Program source paths bound to them, any
// overlay entries proven by Round-1 provenance to have supplied or been derived
// from those sources, and agreeing virtual dependencies actually loaded by
// Round 1's Programs. Distinct buffers, differently frozen canonical targets,
// and unchanged dependencies are preserved without disk reads or O(N) scans.
func (o *programOverlay) applyOverrides(
	overrides map[string]string,
	sourcePathsByTarget map[string][]string,
	overlayFS *hostfs.OverlayVFS,
	diskFS vfs.FS,
	sourceFS vfs.FS,
	configDirectory string,
	currentDirectory string,
) map[string]string {
	roundFiles := maps.Clone(o.files)
	if roundFiles == nil {
		roundFiles = make(map[string]string, len(overrides)*2)
	}
	if len(overrides) == 0 {
		return roundFiles
	}
	if overlayFS == nil && len(o.files) > 0 {
		overlayFS, _ = hostfs.NewOverlayVFS(sourceFS, o.files).(*hostfs.OverlayVFS)
	}

	changed := make(map[string]string, len(overrides)*2)
	explicitChanged := make(map[string]struct{}, len(overrides)*2)
	markChanged := func(path string, text string) {
		if path == "" {
			return
		}
		changed[path] = text
		explicitChanged[path] = struct{}{}
	}
	canWriteDerived := func(targetCanonID string, path string) bool {
		if path == "" {
			return false
		}
		if targetCanonID == "" {
			return true
		}
		if frozen := o.protectedCanonical[rslintconfig.ExactPathID(path)]; frozen != "" &&
			rslintconfig.ExactPathID(frozen) != targetCanonID {
			return false
		}
		return true
	}
	markProvenance := func(targetPath string, targetCanon string, targetCanonID string, lookupPath string, text string) {
		if overlayFS == nil {
			return
		}
		key, initialText, ok := overlayFS.ResolveVirtualFile(lookupPath)
		if !ok {
			return
		}
		if canWriteDerived(targetCanonID, key) {
			markChanged(key, text)
			origin := key
			if root, hasRoot := o.suppliedBy[key]; hasRoot && canWriteDerived(targetCanonID, root) {
				origin = root
				markChanged(origin, text)
			}
			for _, derived := range o.derivedFrom[origin] {
				if canWriteDerived(targetCanonID, derived) {
					markChanged(derived, text)
				}
			}
		}
		if o.readTracker != nil && targetCanon != "" {
			o.ensureDepsByCanonical(diskFS, sourceFS)
			if len(o.depsByCanonical) > 0 {
				canonIDs := [2]string{targetCanonID, ""}
				nCanon := 1
				if !diskFS.CaseSensitivity().IsCaseSensitive() && sourceFS != nil {
					if folded := hostfs.VFSRealpath(sourceFS, targetCanon); folded != "" &&
						rslintconfig.PathsEqual(targetCanon, folded, false) {
						if foldedID := rslintconfig.ExactPathID(folded); foldedID != canonIDs[0] {
							canonIDs[1] = foldedID
							nCanon = 2
						}
					}
				}
				for i := range nCanon {
					for _, dep := range o.depsByCanonical[canonIDs[i]] {
						if dep == targetPath || !canWriteDerived(targetCanonID, dep) {
							continue
						}
						if depText, exists := o.files[dep]; !exists || depText != initialText {
							continue
						}
						markChanged(dep, text)
						depOrigin := dep
						if root, hasRoot := o.suppliedBy[dep]; hasRoot && canWriteDerived(targetCanonID, root) {
							depOrigin = root
							markChanged(depOrigin, text)
						}
						for _, derived := range o.derivedFrom[depOrigin] {
							if canWriteDerived(targetCanonID, derived) {
								markChanged(derived, text)
							}
						}
					}
				}
			}
		}
	}

	for targetPath, text := range overrides {
		markChanged(targetPath, text)
		targetCanon := o.protectedCanonical[rslintconfig.ExactPathID(targetPath)]
		if targetCanon == "" && (overlayFS != nil || len(sourcePathsByTarget[targetPath]) > 0) {
			targetCanon = rslintconfig.FreezeFileIdentity(targetPath, diskFS).CanonicalPath
		}
		targetCanonID := rslintconfig.ExactPathID(targetCanon)
		for _, derived := range o.derivedFrom[targetPath] {
			if canWriteDerived(targetCanonID, derived) {
				markChanged(derived, text)
			}
		}
		if sourcePaths := sourcePathsByTarget[targetPath]; len(sourcePaths) > 0 {
			for _, sourcePath := range sourcePaths {
				if canWriteDerived(targetCanonID, sourcePath) {
					markChanged(sourcePath, text)
				}
				markProvenance(targetPath, targetCanon, targetCanonID, sourcePath, text)
			}
		} else {
			markProvenance(targetPath, targetCanon, targetCanonID, targetPath, text)
		}
	}

	addEquivalentFileContentPathsWithIndex(
		changed,
		configDirectory,
		currentDirectory,
		diskFS,
		o.protectedCanonical,
		true,
		o.hasDistinctProtectedCanonical,
		nil,
	)
	for path, text := range changed {
		existingKey, _, hadRound1 := (&hostfs.OverlayVFS{VirtualFiles: o.files}).ResolveDirectVirtualFile(path)
		if _, explicit := explicitChanged[path]; !explicit {
			if hadRound1 {
				// Preserve independent Round-1 buffers that did not supply the edited source.
				continue
			}
		} else if hadRound1 && existingKey != path {
			roundFiles[existingKey] = text
		}
		roundFiles[path] = text
	}
	return roundFiles
}
