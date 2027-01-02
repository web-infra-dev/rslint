package lsp

import (
	"slices"
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"

	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
)

func isURIScheme(scheme string) bool {
	if len(scheme) == 0 {
		return false
	}
	if !tspath.IsVolumeCharacter(scheme[0]) {
		return false
	}
	for i := 1; i < len(scheme); i++ {
		c := scheme[i]
		if tspath.IsVolumeCharacter(c) || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.' {
			continue
		}
		return false
	}
	return true
}

// isDiskDocumentURI reports whether uri refers to a disk-backed document
// (file:// URI or raw filesystem path) rather than a virtual/non-disk URI
// scheme such as untitled: or vscode-notebook-cell:.
func isDiskDocumentURI(uri lsproto.DocumentUri) bool {
	s := string(uri)
	if s == "" {
		return false
	}
	colon := strings.IndexByte(s, ':')
	if colon < 0 {
		return true
	}
	if colon == 1 && tspath.IsVolumeCharacter(s[0]) {
		return true
	}
	if colon > 0 && isURIScheme(s[:colon]) {
		return strings.EqualFold(s[:colon], "file")
	}
	return true
}

func (s *Server) currentEditorOverlayFSForTarget(
	uri lsproto.DocumentUri,
	target target.File,
) vfs.FS {
	content, open := s.documents[uri]
	files, _ := s.currentEditorOverlayFilesForFrozenTarget(uri, target, content, open)
	return newCachedLintTargetOverlayFS(s.fs, files, target)
}

// currentEditorOverlayFilesForFrozenTarget resolves every other open document
// normally, but inserts the selected document only under the identity frozen
// by documentLintSnapshot. Re-resolving the selected URI here could mix two
// symlink generations between config/project selection and Program creation.
func (s *Server) currentEditorOverlayFilesForFrozenTarget(
	uri lsproto.DocumentUri,
	target target.File,
	targetContent string,
	includeTarget bool,
) (map[string]string, bool) {
	files := make(map[string]string, len(s.documents)*2)
	contentByPhysicalPath := make(map[string]string, len(s.documents))
	aliasesConflict := false
	add := func(filePath string, content string) {
		physicalPath := s.addEditorOverlayFile(files, filePath, content)
		if previous, exists := contentByPhysicalPath[physicalPath]; exists && previous != content {
			aliasesConflict = true
		}
		contentByPhysicalPath[physicalPath] = content
	}
	for documentURI, documentContent := range s.documents {
		if documentURI == uri || !isDiskDocumentURI(documentURI) {
			continue
		}
		add(uriToPath(documentURI), documentContent)
	}
	if includeTarget {
		physicalPath := frozenLintTargetPhysicalPathID(target, s.fs)
		if previous, exists := contentByPhysicalPath[physicalPath]; exists && previous != targetContent {
			aliasesConflict = true
		}
		contentByPhysicalPath[physicalPath] = targetContent
		addEditorOverlayTarget(files, target, targetContent)
	}
	return files, aliasesConflict
}

func frozenLintTargetPhysicalPathID(target target.File, fs vfs.FS) string {
	filePath := target.CanonicalPath
	if filePath == "" {
		filePath = target.Path
	}
	caseSensitive := true
	if fs != nil {
		caseSensitive = fs.CaseSensitivity().IsCaseSensitive()
	}
	return lspLexicalPathID(filePath, caseSensitive)
}

type frozenLintTargetOverlayCache struct {
	realpath       sync.Map // tspath.RootedPath -> tspath.RootedPath
	entries        sync.Map // tspath.RootedDirectoryPath -> hostfs.AccessibleDirectoryEntries
	dirMissOverlay sync.Map // tspath.RootedDirectoryPath -> bool
}

type frozenLintTargetOverlayFS struct {
	vfs.FS
	overlayFiles     map[string]string
	overlayBaseNames map[string]struct{}
	lexicalPathID    string
	canonicalPathID  string
	canonicalPath    string
	cache            *frozenLintTargetOverlayCache
}

var (
	_ hostfs.AccessibleDirectoryEntriesFS       = (*frozenLintTargetOverlayFS)(nil)
	_ hostfs.CachedAccessibleDirectoryEntriesFS = (*frozenLintTargetOverlayFS)(nil)
	_ hostfs.OverlayProbeFS                     = (*frozenLintTargetOverlayFS)(nil)
)

func (fs *frozenLintTargetOverlayFS) ProbeOverlay(probe hostfs.OverlayProbe) bool {
	return fs != nil && probe.Has(fs.FS)
}

func (fs *frozenLintTargetOverlayFS) HasCachedMetadata() bool {
	return fs != nil && fs.cache != nil
}

func (fs *frozenLintTargetOverlayFS) CachedAccessibleEntriesWithCompleteness(
	path tspath.RootedDirectoryPath,
	probe hostfs.CachedDirectoryEntriesProbe,
) (hostfs.AccessibleDirectoryEntries, bool) {
	if fs == nil || fs.cache == nil {
		return hostfs.AccessibleDirectoryEntries{}, false
	}
	if cached, ok := fs.cache.entries.Load(path); ok {
		return cached.(hostfs.AccessibleDirectoryEntries), true //nolint:forcetypeassert // Private map stores only hostfs.AccessibleDirectoryEntries.
	}
	if len(fs.overlayFiles) == 0 {
		return probe.Lookup(fs.FS, path)
	}
	return hostfs.AccessibleDirectoryEntries{}, false
}

func newCachedLintTargetOverlayFS(baseFS vfs.FS, files map[string]string, target target.File) vfs.FS {
	// Wrap BundledFS outside a single OS-backed projectfs.CachedFS so disk
	// lookups share one unified Stat / hierarchical Realpath cache, and keep
	// lightweight overlay-aware caching on frozenLintTargetOverlayFS instead of
	// double-wrapping projectfs.CachedFS.
	var diskFS vfs.FS
	if baseFS != nil {
		diskFS = projectfs.BundledFS(projectfs.CachedFS(baseFS))
	}
	fs := newFrozenLintTargetOverlayFSWithBase(diskFS, files, target, true)
	return fs
}

func newFrozenLintTargetOverlayFS(baseFS vfs.FS, files map[string]string, target target.File) *frozenLintTargetOverlayFS {
	if baseFS != nil {
		baseFS = projectfs.BundledFS(baseFS)
	}
	return newFrozenLintTargetOverlayFSWithBase(baseFS, files, target, false)
}

func newFrozenLintTargetOverlayFSWithBase(baseFS vfs.FS, files map[string]string, target target.File, cached bool) *frozenLintTargetOverlayFS {
	caseSensitive := true
	if baseFS != nil {
		caseSensitive = baseFS.CaseSensitivity().IsCaseSensitive()
	}
	canonicalPath := target.CanonicalPath
	if canonicalPath == "" {
		canonicalPath = target.Path
	}
	canonicalPath = tspath.NormalizePath(canonicalPath)
	overlay := hostfs.NewTypedOverlayVFS(baseFS, files)
	if cached {
		overlay = overlay.Snapshot()
	}
	var overlayBaseNames map[string]struct{}
	if len(overlay.VirtualFiles) > 0 {
		cs := hostfs.CaseSensitivityFromBool(caseSensitive)
		overlayBaseNames = make(map[string]struct{}, len(overlay.VirtualFiles))
		for filePath := range overlay.VirtualFiles {
			base := tspath.GetBaseFileName(tspath.NormalizePath(filePath))
			overlayBaseNames[cs.Canonicalize(base)] = struct{}{}
		}
	}
	fs := &frozenLintTargetOverlayFS{
		FS:               overlay,
		overlayFiles:     overlay.VirtualFiles,
		overlayBaseNames: overlayBaseNames,
		lexicalPathID:    lspLexicalPathID(target.Path, caseSensitive),
		canonicalPathID:  lspLexicalPathID(canonicalPath, caseSensitive),
		canonicalPath:    canonicalPath,
	}
	if cached {
		fs.cache = &frozenLintTargetOverlayCache{}
	}
	return fs
}

func (fs *frozenLintTargetOverlayFS) Realpath(filePath tspath.RootedPath) tspath.RootedPath {
	caseSensitive := fs.CaseSensitivity().IsCaseSensitive()
	pathID := lspLexicalPathID(filePath.AsString(), caseSensitive)
	if pathID == fs.lexicalPathID || pathID == fs.canonicalPathID {
		return lspToRootedPath(fs.canonicalPath)
	}
	if fs.cache != nil {
		if cached, ok := fs.cache.realpath.Load(filePath); ok {
			return cached.(tspath.RootedPath) //nolint:forcetypeassert // Private map stores only tspath.RootedPath.
		}
	}
	var resolved tspath.RootedPath
	// Fast-path existing disk paths via overlay.BaseFS() (never fs.FS, which
	// synthesizes Stat entries for unsaved virtual files) so existing files do
	// not walk parent ancestry through FreezeFileIdentity, while unsaved
	// virtual files behind symlinked directories still resolve via ancestry.
	if overlay, ok := fs.FS.(*hostfs.OverlayVFS); ok {
		if base := overlay.BaseFS(); base != nil && base.Stat(filePath) != nil {
			if canonical := base.Realpath(filePath); canonical != "" {
				resolved = lspToRootedPath(tspath.NormalizePath(canonical.AsString()))
			}
		}
	}
	if resolved == "" {
		resolved = lspToRootedPath(config.FreezeFileIdentity(filePath.AsString(), fs.FS).CanonicalPath)
	}
	if fs.cache != nil {
		fs.cache.realpath.Store(hostfs.CloneRootedPath(filePath), resolved)
	}
	return resolved
}

// A project can name an unsaved file through a different directory alias than
// its editor URI. Resolve that alias's existing ancestry before consulting the
// overlay; the missing suffix cannot be resolved by the disk filesystem alone.
func (fs *frozenLintTargetOverlayFS) ReadFile(filePath tspath.RootedFilePath) (string, bool) {
	if content, ok := fs.FS.ReadFile(filePath); ok {
		return content, true
	}
	if len(fs.overlayFiles) == 0 {
		return "", false
	}
	if canonical, overlay := fs.overlayPath(filePath.AsString()); overlay {
		if rooted, ok := lspTryRootedFilePath(canonical); ok {
			return fs.FS.ReadFile(rooted)
		}
	}
	return "", false
}

func (fs *frozenLintTargetOverlayFS) FileExists(filePath tspath.RootedFilePath) bool {
	if fs.FS.FileExists(filePath) {
		return true
	}
	if len(fs.overlayFiles) == 0 {
		return false
	}
	_, overlay := fs.overlayPath(filePath.AsString())
	return overlay
}

func (fs *frozenLintTargetOverlayFS) Stat(filePath tspath.RootedPath) vfs.FileInfo {
	if info := fs.FS.Stat(filePath); info != nil {
		return info
	}
	if len(fs.overlayFiles) == 0 {
		return nil
	}
	if canonical, overlay := fs.overlayPath(filePath.AsString()); overlay {
		return fs.FS.Stat(lspToRootedPath(canonical))
	}
	return nil
}

func (fs *frozenLintTargetOverlayFS) DirectoryExists(directory tspath.RootedDirectoryPath) bool {
	if fs.FS.DirectoryExists(directory) {
		return true
	}
	if len(fs.overlayFiles) == 0 {
		return false
	}
	if fs.cache != nil {
		if cached, ok := fs.cache.dirMissOverlay.Load(directory); ok {
			return cached.(bool) //nolint:forcetypeassert // Private map stores only bool.
		}
	}
	canonical := fs.Realpath(directory.AsPath()).AsString()
	caseSensitive := fs.CaseSensitivity().IsCaseSensitive()
	exists := false
	for filePath := range fs.overlayFiles {
		if relative, within := config.RelativePathWithinConfigRoot(filePath, canonical, caseSensitive); within && relative != "" {
			exists = true
			break
		}
	}
	if fs.cache != nil {
		fs.cache.dirMissOverlay.Store(hostfs.CloneRootedDirectoryPath(directory), exists)
	}
	return exists
}

func (fs *frozenLintTargetOverlayFS) GetAccessibleEntries(directory tspath.RootedDirectoryPath) vfs.Entries {
	if fs.cache != nil {
		return fs.GetAccessibleEntriesWithCompleteness(directory).Entries
	}
	return fs.getAccessibleEntries(directory, false).Entries
}

func (fs *frozenLintTargetOverlayFS) GetAccessibleEntriesWithCompleteness(directory tspath.RootedDirectoryPath) hostfs.AccessibleDirectoryEntries {
	if fs.cache != nil {
		if cached, ok := fs.cache.entries.Load(directory); ok {
			return cached.(hostfs.AccessibleDirectoryEntries) //nolint:forcetypeassert // Private map stores only hostfs.AccessibleDirectoryEntries.
		}
		entries := fs.getAccessibleEntries(directory, true)
		actual, _ := fs.cache.entries.LoadOrStore(hostfs.CloneRootedDirectoryPath(directory), entries)
		return actual.(hostfs.AccessibleDirectoryEntries) //nolint:forcetypeassert // Private map stores only hostfs.AccessibleDirectoryEntries.
	}
	return fs.getAccessibleEntries(directory, true)
}

func (fs *frozenLintTargetOverlayFS) getAccessibleEntries(directory tspath.RootedDirectoryPath, checkCompleteness bool) hostfs.AccessibleDirectoryEntries {
	var base hostfs.AccessibleDirectoryEntries
	if checkCompleteness {
		base = hostfs.GetAccessibleEntriesWithCompleteness(fs.FS, directory)
	} else {
		base.Entries = fs.FS.GetAccessibleEntries(directory)
	}
	if len(fs.overlayFiles) == 0 {
		return base
	}
	canonical := fs.Realpath(directory.AsPath()).AsString()
	if canonical == tspath.NormalizePath(directory.AsString()) {
		return base
	}
	entries := base.Entries
	entries.Files = slices.Clone(entries.Files)
	entries.Directories = slices.Clone(entries.Directories)
	caseSensitive := fs.CaseSensitivity().IsCaseSensitive()
	addedOverlay := false
	// Project only editor entries. Keep the selected lexical buffer reachable
	// if its alias moves, and preserve the underlying directory's disk view.
	for filePath := range fs.overlayFiles {
		if relative, within := config.RelativePathWithinConfigRoot(filePath, canonical, caseSensitive); within && relative != "" {
			addedOverlay = true
			name, _, nested := strings.Cut(relative, "/")
			if nested {
				if !slices.Contains(entries.Directories, name) {
					entries.Directories = append(entries.Directories, name)
				}
			} else if !slices.Contains(entries.Files, name) {
				entries.Files = append(entries.Files, name)
			}
		}
	}
	slices.Sort(entries.Files)
	slices.Sort(entries.Directories)
	if !checkCompleteness {
		return hostfs.AccessibleDirectoryEntries{Entries: entries}
	}
	if base.Complete {
		return hostfs.AccessibleDirectoryEntries{Entries: entries, Complete: true}
	}
	if !addedOverlay {
		return hostfs.AccessibleDirectoryEntries{Entries: entries, Complete: false}
	}
	complete := false
	if overlay, ok := fs.FS.(*hostfs.OverlayVFS); ok {
		complete = overlay.BaseFS() == nil || !overlay.BaseFS().DirectoryExists(directory)
	}
	return hostfs.AccessibleDirectoryEntries{Entries: entries, Complete: complete}
}

func (fs *frozenLintTargetOverlayFS) ReadSourceBOM(filePath string) (bool, error) {
	if len(fs.overlayFiles) == 0 {
		return utils.ReadSourceBOM(fs.FS, filePath)
	}
	if overlay, ok := fs.FS.(*hostfs.OverlayVFS); ok && overlay.HasVirtualFile(filePath) {
		return utils.ReadSourceBOM(fs.FS, filePath)
	}
	if canonical, overlay := fs.overlayPath(filePath); overlay {
		return utils.ReadSourceBOM(fs.FS, canonical)
	}
	return utils.ReadSourceBOM(fs.FS, filePath)
}

func (fs *frozenLintTargetOverlayFS) overlayPath(filePath string) (string, bool) {
	if len(fs.overlayFiles) == 0 {
		return "", false
	}
	if len(fs.overlayBaseNames) > 0 {
		caseSensitive := fs.CaseSensitivity().IsCaseSensitive()
		pathID := lspLexicalPathID(filePath, caseSensitive)
		if pathID != fs.lexicalPathID && pathID != fs.canonicalPathID {
			baseName := tspath.GetBaseFileName(tspath.NormalizePath(filePath))
			if !caseSensitive {
				baseName = tspath.CaseInsensitive.Canonicalize(baseName)
			}
			if _, ok := fs.overlayBaseNames[baseName]; !ok {
				return "", false
			}
		}
	}
	canonical := fs.Realpath(lspToRootedPath(filePath)).AsString()
	_, overlay := fs.overlayFiles[hostfs.NormalizeAbsoluteDrive(tspath.NormalizePath(canonical))]
	return canonical, overlay
}

func addEditorOverlayTarget(files map[string]string, target target.File, content string) {
	if target.Path != "" {
		files[hostfs.NormalizeAbsoluteDrive(tspath.NormalizePath(target.Path))] = content
	}
	if target.CanonicalPath != "" {
		files[hostfs.NormalizeAbsoluteDrive(tspath.NormalizePath(target.CanonicalPath))] = content
	}
}

func (s *Server) addEditorOverlayFile(files map[string]string, filePath string, content string) string {
	filePath = tspath.NormalizePath(filePath)
	// Use one overlay key for drive aliases, so the selected target's later
	// write replaces any competing editor content for its physical file.
	files[hostfs.NormalizeAbsoluteDrive(filePath)] = content
	caseSensitive := true
	if s.fs != nil {
		caseSensitive = s.fs.CaseSensitivity().IsCaseSensitive()
	}
	if s.fs == nil {
		return lspLexicalPathID(filePath, caseSensitive)
	}
	if realPath := config.FreezeFileIdentity(filePath, s.fs).CanonicalPath; realPath != "" {
		files[hostfs.NormalizeAbsoluteDrive(realPath)] = content
		return lspLexicalPathID(realPath, caseSensitive)
	}
	return lspLexicalPathID(filePath, caseSensitive)
}
