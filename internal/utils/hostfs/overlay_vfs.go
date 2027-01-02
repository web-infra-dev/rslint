package hostfs

import (
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/utils/sourcebom"
)

type overlayDirEntries struct {
	files       []string
	directories []string
}

type overlaySnapshotIndex struct {
	// dirEntries maps each normalized directory key (produced by
	// overlayQueryDirKey / trimOverlayDirKey) to its deduplicated, sorted
	// direct virtual children. Every ancestor directory of every virtual file
	// has an entry here, so key presence also answers DirectoryExists in O(1).
	dirEntries     map[string]overlayDirEntries
	hasPackageJSON bool
}

type OverlayVFS struct {
	fs           vfs.FS
	VirtualFiles map[string]string
	index        *overlaySnapshotIndex
}

var (
	_ vfs.FS                       = (*OverlayVFS)(nil)
	_ AccessibleDirectoryEntriesFS = (*OverlayVFS)(nil)
	_ overlayProbeFS               = (*OverlayVFS)(nil)
)

// Snapshot pins the virtual entries for a reader's lifetime and builds an
// immutable directory index for O(1) DirectoryExists and GetAccessibleEntries
// lookups. The base owns its own generation. Cloning the map shares the
// immutable strings.
func (f *OverlayVFS) Snapshot() *OverlayVFS {
	cloned := maps.Clone(f.VirtualFiles)
	return &OverlayVFS{
		fs:           f.fs,
		VirtualFiles: cloned,
		index:        buildOverlaySnapshotIndex(cloned),
	}
}

func (f *OverlayVFS) NextSourceFS() vfs.FS {
	return NewOverlayVFS(NextSourceFS(f.fs), f.VirtualFiles)
}

func (f *OverlayVFS) InvalidateSourceFS(timestampsOnly bool) {
	InvalidateSourceFS(f.fs, timestampsOnly)
}

func (vfs *OverlayVFS) Chtimes(path tspath.RootedPath, atime time.Time, mtime time.Time) error {
	return vfs.fs.Chtimes(path, atime, mtime)
}
func (vfs *OverlayVFS) CaseSensitivity() tspath.CaseSensitivity {
	return vfs.fs.CaseSensitivity()
}

// BaseFS returns the underlying filesystem wrapped by this overlay.
func (vfs *OverlayVFS) BaseFS() vfs.FS {
	if vfs == nil {
		return nil
	}
	return vfs.fs
}

func (vfs *OverlayVFS) FileExists(path tspath.RootedFilePath) bool {
	pathStr := path.AsString()
	if _, _, ok := vfs.ResolveDirectVirtualFile(pathStr); ok {
		return true
	}
	if vfs.fs.FileExists(path) {
		return true
	}
	if len(vfs.VirtualFiles) == 0 {
		return false
	}
	_, _, ok := vfs.resolveRealpathVirtualFile(pathStr)
	return ok
}

// HasVirtualFile reports whether path resolves to an overlaid virtual file
// rather than the underlying filesystem.
func (vfs *OverlayVFS) HasVirtualFile(path string) bool {
	_, ok := vfs.virtualFile(path)
	return ok
}

func (vfs *OverlayVFS) ReadFile(path tspath.RootedFilePath) (contents string, ok bool) {
	if src, ok := vfs.virtualFile(path.AsString()); ok {
		return strings.TrimPrefix(src, sourcebom.BOM), ok
	}
	return vfs.fs.ReadFile(path)
}

// ReadSourceBOM answers for content this overlay supplies; anything else is the
// underlying file system's to answer. See [sourcebom.BOMSource].
func (vfs *OverlayVFS) ReadSourceBOM(path string) (bool, error) {
	if src, ok := vfs.virtualFile(path); ok {
		return strings.HasPrefix(src, sourcebom.BOM), nil
	}
	return sourcebom.ReadSourceBOM(vfs.fs, path)
}

func (vfs *OverlayVFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	if len(vfs.VirtualFiles) == 0 {
		return vfs.fs.DirectoryExists(path)
	}
	if vfs.index != nil {
		if _, ok := vfs.index.dirEntries[overlayQueryDirKey(path)]; ok {
			return true
		}
		return vfs.fs.DirectoryExists(path)
	}
	normalizedPath := tspath.NormalizePath(path.AsString())
	if !strings.HasSuffix(normalizedPath, "/") {
		normalizedPath = normalizedPath + "/"
	}
	alternatePath := alternateAbsoluteDrivePath(normalizedPath)
	for virtualFilePath := range vfs.VirtualFiles {
		if strings.HasPrefix(virtualFilePath, normalizedPath) ||
			(alternatePath != "" && strings.HasPrefix(virtualFilePath, alternatePath)) {
			return true
		}
	}

	return vfs.fs.DirectoryExists(path)
}

func (f *OverlayVFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	return f.getAccessibleEntries(path, false).Entries
}

func (f *OverlayVFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) AccessibleDirectoryEntries {
	return f.getAccessibleEntries(path, true)
}

func (f *OverlayVFS) getAccessibleEntries(path tspath.RootedDirectoryPath, checkCompleteness bool) AccessibleDirectoryEntries {
	if f == nil {
		return AccessibleDirectoryEntries{}
	}
	if len(f.VirtualFiles) == 0 {
		if f.fs == nil {
			return AccessibleDirectoryEntries{}
		}
		if checkCompleteness {
			return getAccessibleEntriesComplete(f.fs, path)
		}
		return AccessibleDirectoryEntries{Entries: f.fs.GetAccessibleEntries(path)}
	}
	var result vfs.Entries
	var baseComplete bool
	cs := tspath.CaseSensitive
	if f.fs != nil {
		cs = f.CaseSensitivity()
		if checkCompleteness {
			base := getAccessibleEntriesComplete(f.fs, path)
			result = base.Entries
			baseComplete = base.Complete
		} else {
			result = f.fs.GetAccessibleEntries(path)
		}
	}

	var overlayAdded bool
	if f.index != nil {
		if entry, ok := f.index.dirEntries[overlayQueryDirKey(path)]; ok {
			overlayAdded = len(entry.files) > 0 || len(entry.directories) > 0
			result.Files = mergeSortedOverlayEntries(result.Files, entry.files, cs)
			result.Directories = mergeSortedOverlayEntries(result.Directories, entry.directories, cs)
		}
	} else {
		files, directories := f.directVirtualEntries(path)
		overlayAdded = files.Len() > 0 || directories.Len() > 0
		result.Files = mergeOverlayEntries(result.Files, files, cs)
		result.Directories = mergeOverlayEntries(result.Directories, directories, cs)
	}
	if !checkCompleteness {
		return AccessibleDirectoryEntries{Entries: result}
	}
	if baseComplete {
		return AccessibleDirectoryEntries{Entries: result, Complete: true}
	}
	if !overlayAdded {
		return AccessibleDirectoryEntries{Entries: result, Complete: false}
	}
	// The base filesystem returned an empty or incomplete listing while this
	// overlay supplied entries for path. If path exists as a directory on the
	// base filesystem (for example, an execute-only 0111 directory whose
	// ReadDir failed with EACCES), the merged listing cannot prove that
	// unlisted disk entries are absent.
	complete := f.fs == nil || !f.fs.DirectoryExists(path)
	return AccessibleDirectoryEntries{Entries: result, Complete: complete}
}

func (f *OverlayVFS) directoryEntriesComplete(path tspath.RootedDirectoryPath, entries vfs.Entries) bool {
	if f == nil || !hasDirectoryEntries(entries) {
		return false
	}
	if len(f.VirtualFiles) == 0 {
		if f.fs == nil {
			return false
		}
		return directoryEntriesComplete(f.fs, path, entries)
	}
	if f.index != nil {
		entry, ok := f.index.dirEntries[overlayQueryDirKey(path)]
		if !ok || (len(entry.files) == 0 && len(entry.directories) == 0) {
			if f.fs == nil {
				return false
			}
			return directoryEntriesComplete(f.fs, path, entries)
		}
		if f.fs == nil {
			return true
		}
		// When the underlying filesystem cannot itself produce partial non-empty
		// listings, any entry not supplied by this overlay proves the base listing
		// was readable and non-empty. Fail closed immediately on invalid delegates
		// without probing f.fs, and never re-read f.fs's directory entries here.
		switch classifyBaseDirectoryEntries(f.fs, path) {
		case baseDirEntriesInvalid:
			return false
		case baseDirEntriesComplete:
			if hasNonSortedOverlayEntry(entries, entry.files, entry.directories) {
				return true
			}
		}
		return !f.fs.DirectoryExists(path)
	}
	files, directories := f.directVirtualEntries(path)
	if files.Len() == 0 && directories.Len() == 0 {
		if f.fs == nil {
			return false
		}
		return directoryEntriesComplete(f.fs, path, entries)
	}
	if f.fs == nil {
		return true
	}
	// When the underlying filesystem cannot itself produce partial non-empty
	// listings, any entry not supplied by this overlay proves the base listing
	// was readable and non-empty. Fail closed immediately on invalid delegates
	// without probing f.fs, and never re-read f.fs's directory entries here.
	switch classifyBaseDirectoryEntries(f.fs, path) {
	case baseDirEntriesInvalid:
		return false
	case baseDirEntriesComplete:
		if hasNonOverlayEntry(entries, files, directories) {
			return true
		}
	}
	return !f.fs.DirectoryExists(path)
}

func (f *OverlayVFS) directVirtualEntries(path tspath.RootedDirectoryPath) (files, directories collections.Set[string]) {
	if len(f.VirtualFiles) == 0 {
		return files, directories
	}
	normalizedPath := tspath.NormalizePath(path.AsString())
	if !strings.HasSuffix(normalizedPath, "/") {
		normalizedPath = normalizedPath + "/"
	}
	alternatePath := alternateAbsoluteDrivePath(normalizedPath)

	for virtualFilePath := range f.VirtualFiles {
		withoutPrefix, found := strings.CutPrefix(virtualFilePath, normalizedPath)
		if !found && alternatePath != "" {
			withoutPrefix, found = strings.CutPrefix(virtualFilePath, alternatePath)
		}
		if !found {
			continue
		}

		if slashIndex := strings.IndexByte(withoutPrefix, '/'); slashIndex >= 0 {
			directories.Add(withoutPrefix[:slashIndex])
		} else {
			files.Add(withoutPrefix)
		}
	}
	return files, directories
}

func hasNonOverlayEntry(entries vfs.Entries, virtualFiles, virtualDirs collections.Set[string]) bool {
	for _, name := range entries.Files {
		if !virtualFiles.Has(name) {
			return true
		}
	}
	for _, name := range entries.Directories {
		if !virtualDirs.Has(name) {
			return true
		}
	}
	return false
}

func hasNonSortedOverlayEntry(entries vfs.Entries, virtualFiles, virtualDirs []string) bool {
	for _, name := range entries.Files {
		if _, found := slices.BinarySearch(virtualFiles, name); !found {
			return true
		}
	}
	for _, name := range entries.Directories {
		if _, found := slices.BinarySearch(virtualDirs, name); !found {
			return true
		}
	}
	return false
}

func buildOverlaySnapshotIndex(virtualFiles map[string]string) *overlaySnapshotIndex {
	if len(virtualFiles) == 0 {
		return nil
	}
	type dirBuilder struct {
		files       []string
		directories []string
	}
	builders := make(map[string]*dirBuilder)
	hasPackageJSON := false
	for virtualFilePath := range virtualFiles {
		if !hasPackageJSON && isCaseInsensitivePackageJSONPath(virtualFilePath) {
			hasPackageJSON = true
		}
		canonical := NormalizeAbsoluteDrive(virtualFilePath)
		idx := strings.LastIndexByte(canonical, '/')
		if idx < 0 {
			continue
		}
		dirKey := trimOverlayDirKey(canonical[:idx+1])
		b, existed := builders[dirKey]
		if !existed {
			b = &dirBuilder{}
			builders[dirKey] = b
		}
		b.files = append(b.files, canonical[idx+1:])
		if existed {
			continue
		}
		// Walk ancestor directories upward until reaching an already-indexed
		// ancestor, whose own ancestor chain is already populated.
		for idx > 0 {
			parentIdx := strings.LastIndexByte(canonical[:idx], '/')
			if parentIdx < 0 {
				break
			}
			childDir := canonical[parentIdx+1 : idx]
			parentKey := trimOverlayDirKey(canonical[:parentIdx+1])
			parent, parentExisted := builders[parentKey]
			if !parentExisted {
				parent = &dirBuilder{}
				builders[parentKey] = parent
			}
			parent.directories = append(parent.directories, childDir)
			if parentExisted {
				break
			}
			idx = parentIdx
		}
	}
	dirEntries := make(map[string]overlayDirEntries, len(builders))
	for dirKey, b := range builders {
		if len(b.files) > 1 {
			slices.Sort(b.files)
			b.files = slices.Compact(b.files)
		}
		if len(b.directories) > 1 {
			slices.Sort(b.directories)
			b.directories = slices.Compact(b.directories)
		}
		dirEntries[dirKey] = overlayDirEntries{
			files:       b.files,
			directories: b.directories,
		}
	}
	return &overlaySnapshotIndex{
		dirEntries:     dirEntries,
		hasPackageJSON: hasPackageJSON,
	}
}

const (
	// MaxOverlayUnwrapDepth bounds VFS wrapper traversal depth for overlay
	// probing, completeness checks, and cached directory-entry unwrapping.
	MaxOverlayUnwrapDepth = 32
	maxOverlayUnwrapSteps = 128
)

type overlayProbeMode uint8

const (
	overlayProbePackageJSON overlayProbeMode = iota
	overlayProbeVirtualEntries
)

type overlayProbeState struct {
	mode          overlayProbeMode
	steps         int
	hitDepthLimit bool
	first         vfs.FS
	firstDepth    int
	seen          map[vfs.FS]int
}

func (s *overlayProbeState) visit(fsys vfs.FS, depth int) bool {
	if s == nil {
		return true
	}
	if s.steps >= maxOverlayUnwrapSteps {
		return false
	}
	if IsComparableFS(fsys) {
		switch s.first {
		case nil:
			s.first = fsys
			s.firstDepth = depth
		case fsys:
			if !s.hitDepthLimit || depth >= s.firstDepth {
				return false
			}
			s.firstDepth = depth
		default:
			if s.seen == nil {
				s.seen = make(map[vfs.FS]int, 8)
			}
			if prevDepth, visited := s.seen[fsys]; visited && (!s.hitDepthLimit || depth >= prevDepth) {
				return false
			}
			s.seen[fsys] = depth
		}
	}
	s.steps++
	return true
}

// OverlayProbe tracks unwrap depth, visited comparable wrappers, and total
// traversal steps while checking whether a filesystem or any wrapped layer
// contains an [OverlayVFS] matching the active query (such as any virtual
// entry or a virtual package.json). Implementers of [OverlayProbeFS] should
// delegate child lookups to p.Has(child) so shared DAG layers are visited once
// and cycles or deep wrapper chains stay strictly bounded.
type OverlayProbe struct {
	depth int
	state *overlayProbeState
}

// Has reports whether fsys or any wrapped filesystem satisfies the active
// overlay probe while advancing the shared depth, visited set, and step bounds.
func (p OverlayProbe) Has(fsys vfs.FS) bool {
	state := p.state
	if state == nil {
		state = &overlayProbeState{}
	}
	return probeOverlay(fsys, p.depth+1, state)
}

// OverlayProbeFS is implemented by VFS wrappers that forward overlay queries
// to underlying filesystems. Wrappers that delegate to another [vfs.FS]
// without exposing it via [SourceSnapshotFSProvider] or BaseFS should
// implement this interface and delegate child checks to probe.Has(child) so
// both [HasOverlayPackageJSON] and [HasVirtualOverlayEntries] traverse the
// wrapper with shared depth, visited-set, and step bounds.
type OverlayProbeFS interface {
	ProbeOverlay(probe OverlayProbe) bool
}

type overlayProbeFS interface {
	probeOverlay(depth int, state *overlayProbeState) bool
}

// HasOverlayPackageJSON reports whether fsys or any wrapped filesystem
// contains an [OverlayVFS] with a virtual package.json entry (matched
// case-insensitively by basename). This unwraps caching, bundling, BOM,
// snapshot-forwarding, and base-exposing layers without changing
// [SourceSnapshotIdentity].
func HasOverlayPackageJSON(fsys vfs.FS) bool {
	state := overlayProbeState{mode: overlayProbePackageJSON}
	return probeOverlay(fsys, 0, &state)
}

// HasVirtualOverlayEntries reports whether fsys or any wrapped filesystem
// contains an [OverlayVFS] with at least one virtual file entry.
func HasVirtualOverlayEntries(fsys vfs.FS) bool {
	state := overlayProbeState{mode: overlayProbeVirtualEntries}
	return probeOverlay(fsys, 0, &state)
}

func probeOverlay(fsys vfs.FS, depth int, state *overlayProbeState) bool {
	for ; !IsNilFS(fsys); depth++ {
		if depth >= MaxOverlayUnwrapDepth {
			if state != nil {
				state.hitDepthLimit = true
			}
			return false
		}
		if !state.visit(fsys, depth) {
			return false
		}
		if checker, ok := fsys.(OverlayProbeFS); ok {
			return checker.ProbeOverlay(OverlayProbe{depth: depth, state: state})
		}
		if checker, ok := fsys.(overlayProbeFS); ok {
			return checker.probeOverlay(depth, state)
		}
		if provider, ok := fsys.(SourceSnapshotFSProvider); ok {
			if next := provider.SourceSnapshotFS(); !IsNilFS(next) && !SameComparableFS(next, fsys) {
				fsys = next
				continue
			}
		}
		if baseProvider, ok := fsys.(interface{ BaseFS() vfs.FS }); ok {
			if next := baseProvider.BaseFS(); !IsNilFS(next) && !SameComparableFS(next, fsys) {
				fsys = next
				continue
			}
		}
		return false
	}
	return false
}

func (f *OverlayVFS) hasDirectOverlayPackageJSON() bool {
	if f == nil || len(f.VirtualFiles) == 0 {
		return false
	}
	if f.index != nil {
		return f.index.hasPackageJSON
	}
	for virtualPath := range f.VirtualFiles {
		if isCaseInsensitivePackageJSONPath(virtualPath) {
			return true
		}
	}
	return false
}

func (f *OverlayVFS) probeOverlay(depth int, state *overlayProbeState) bool {
	if f == nil || depth >= MaxOverlayUnwrapDepth {
		return false
	}
	if state != nil && state.mode == overlayProbeVirtualEntries {
		if len(f.VirtualFiles) > 0 {
			return true
		}
	} else if f.hasDirectOverlayPackageJSON() {
		return true
	}
	return probeOverlay(f.fs, depth+1, state)
}

func isCaseInsensitivePackageJSONPath(fileName string) bool {
	if separator := strings.LastIndexAny(fileName, `/\`); separator >= 0 {
		fileName = fileName[separator+1:]
	}
	const want = "package.json"
	if len(fileName) != len(want) {
		return false
	}
	for i := range len(want) {
		c := fileName[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != want[i] {
			return false
		}
	}
	return true
}

func isNilInterface(v any) bool {
	if v == nil {
		return true
	}
	value := reflect.ValueOf(v)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}

// IsNilFS reports whether fsys is a nil interface or holds a typed-nil value.
func IsNilFS(fsys vfs.FS) bool {
	return isNilInterface(fsys)
}

// IsComparableFS reports whether fsys is non-nil and has a comparable dynamic type.
func IsComparableFS(fsys vfs.FS) bool {
	if fsys == nil {
		return false
	}
	return reflect.ValueOf(fsys).Comparable()
}

// SameComparableFS reports whether left and right have the same comparable
// dynamic type and compare equal without panicking on non-comparable FS values.
func SameComparableFS(left, right vfs.FS) bool {
	if left == nil || right == nil {
		return left == right
	}
	leftVal, rightVal := reflect.ValueOf(left), reflect.ValueOf(right)
	if leftVal.Type() != rightVal.Type() {
		return false
	}
	if !leftVal.Comparable() || !rightVal.Comparable() {
		return false
	}
	return left == right
}

// overlayQueryDirKey converts a queried directory path to the exact key stored
// in overlaySnapshotIndex.dirEntries without allocating a trailing "/" on
// already-normalized non-root paths.
func overlayQueryDirKey(path tspath.RootedDirectoryPath) string {
	normalizedPath := tspath.NormalizePath(path.AsString())
	if normalizedPath == "" {
		return "/"
	}
	if tspath.IsEncodedDynamicFileName(normalizedPath) {
		// GetRootLength treats "^/~ts-uri~/<scheme>/" as a root but
		// "^/~ts-uri~/<scheme>" as a child of "^/", so restore the
		// slash-terminated form used when indexing virtual files.
		normalizedPath = tspath.EnsureTrailingDirectorySeparator(normalizedPath)
	}
	return trimOverlayDirKey(NormalizeAbsoluteDrive(normalizedPath))
}

// trimOverlayDirKey is a one-to-one mapping on slash-terminated directory
// prefixes: it drops a single trailing "/" when doing so cannot collide with a
// tspath root ("/", "c:/", "//server/", "file:///c:/", "^/") or an
// empty-segment double-slash prefix ("/dir//").
func trimOverlayDirKey(p string) string {
	n := len(p)
	if n <= 1 || p[n-1] != '/' || p[n-2] == '/' {
		return p
	}
	if n <= tspath.GetRootLength(p) {
		return p
	}
	return p[:n-1]
}

// mergeSortedOverlayEntries merges immutable, sorted, deduplicated virtual
// entries into base with exact parity to mergeOverlayEntries.
func mergeSortedOverlayEntries(base []string, added []string, cs tspath.CaseSensitivity) []string {
	if len(added) == 0 {
		return base
	}
	if len(base) == 0 {
		return slices.Clone(added)
	}
	var missing []string
	if len(base) <= 16 || len(added) <= 4 {
		for i, name := range added {
			if !slices.Contains(base, name) {
				if missing == nil {
					missing = make([]string, 0, len(added)-i)
				}
				missing = append(missing, name)
			}
		}
	} else {
		baseSet := make(map[string]struct{}, len(base))
		for _, name := range base {
			baseSet[name] = struct{}{}
		}
		for i, name := range added {
			if _, ok := baseSet[name]; !ok {
				if missing == nil {
					missing = make([]string, 0, len(added)-i)
				}
				missing = append(missing, name)
			}
		}
	}
	if len(missing) == 0 {
		return base
	}
	// Keep the cached filesystem's shared backing array intact.
	entries := append(slices.Clip(base), missing...)
	if cs.IsCaseSensitive() {
		slices.Sort(entries)
		return entries
	}
	// Wildcard roots keep the first spelling of a path. Sort virtual aliases
	// beside the disk spelling, after it, without folding the sort order of
	// unrelated names (notably A.js and a.d.ts).
	disk := make(map[string]string, len(base))
	for _, name := range base {
		disk[cs.Canonicalize(name)] = name
	}
	var missingSet map[string]struct{}
	if len(missing) > 8 {
		missingSet = make(map[string]struct{}, len(missing))
		for _, name := range missing {
			missingSet[name] = struct{}{}
		}
	}
	sortName := func(name string) string {
		var isAdded bool
		if missingSet != nil {
			_, isAdded = missingSet[name]
		} else {
			isAdded = slices.Contains(missing, name)
		}
		if isAdded {
			if spelling, ok := disk[cs.Canonicalize(name)]; ok {
				return spelling
			}
		}
		return name
	}
	// missing preserves added's sorted order, so entries[len(base):] is sorted.
	slices.SortStableFunc(entries, func(a, b string) int {
		return strings.Compare(sortName(a), sortName(b))
	})
	return entries
}

// Overwriting a file must not add a second glob match. TypeScript uses
// directory order to resolve extension siblings such as foo.d.ts and foo.js.
func mergeOverlayEntries(base []string, added collections.Set[string], cs tspath.CaseSensitivity) []string {
	if added.Len() == 0 {
		return base
	}
	for _, name := range base {
		added.Delete(name)
		if added.Len() == 0 {
			return base
		}
	}
	// Keep the cached filesystem's shared backing array intact.
	entries := slices.AppendSeq(slices.Clip(base), maps.Keys(added.Keys()))
	if cs.IsCaseSensitive() {
		slices.Sort(entries)
		return entries
	}
	// Wildcard roots keep the first spelling of a path. Sort virtual aliases
	// beside the disk spelling, after it, without folding the sort order of
	// unrelated names (notably A.js and a.d.ts).
	disk := make(map[string]string, len(base))
	for _, name := range base {
		disk[cs.Canonicalize(name)] = name
	}
	sortName := func(name string) string {
		if added.Has(name) {
			if spelling, ok := disk[cs.Canonicalize(name)]; ok {
				return spelling
			}
		}
		return name
	}
	slices.Sort(entries[len(base):])
	slices.SortStableFunc(entries, func(a, b string) int {
		return strings.Compare(sortName(a), sortName(b))
	})
	return entries
}

type overlayVFSFileInfo struct {
	mode fs.FileMode
	name string
	size int64
}

var (
	_ fs.FileInfo = (*overlayVFSFileInfo)(nil)
	_ fs.DirEntry = (*overlayVFSFileInfo)(nil)
)

func (fi *overlayVFSFileInfo) IsDir() bool {
	return fi.mode.IsDir()
}

func (fi *overlayVFSFileInfo) ModTime() time.Time {
	return time.Time{}
}

func (fi *overlayVFSFileInfo) Mode() fs.FileMode {
	return fi.mode
}

func (fi *overlayVFSFileInfo) Name() string {
	return fi.name
}

func (fi *overlayVFSFileInfo) Size() int64 {
	return fi.size
}

func (fi *overlayVFSFileInfo) Sys() any {
	return nil
}

func (fi *overlayVFSFileInfo) Info() (fs.FileInfo, error) {
	return fi, nil
}

func (fi *overlayVFSFileInfo) Type() fs.FileMode {
	return fi.mode.Type()
}

// NewVirtualFileInfo constructs a vfs.FileInfo for a resolved virtual file
// whose raw contents (including any leading UTF-8 BOM) are already known.
func NewVirtualFileInfo(path string, rawContent string) vfs.FileInfo {
	return &overlayVFSFileInfo{
		name: path,
		size: int64(len(strings.TrimPrefix(rawContent, sourcebom.BOM))),
	}
}

func (vfs *OverlayVFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	if src, ok := vfs.virtualFile(path.AsString()); ok {
		return NewVirtualFileInfo(path.AsString(), src)
	}
	return vfs.fs.Stat(path)
}

func (vfs *OverlayVFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	if _, ok := vfs.directVirtualFile(path.AsString()); ok {
		if realPath := vfs.fs.Realpath(path); realPath != "" {
			return realPath
		}
		return path
	}
	return vfs.fs.Realpath(path)
}

func (vfs *OverlayVFS) WriteFile(path tspath.RootedFilePath, data string) error {
	if _, ok := vfs.virtualFile(path.AsString()); ok {
		panic("not implemented: cannot write to overlay file system")
	}
	return vfs.fs.WriteFile(path, data)
}

func (vfs *OverlayVFS) AppendFile(path tspath.RootedFilePath, data string) error {
	if _, ok := vfs.virtualFile(path.AsString()); ok {
		panic("not implemented: cannot append to overlay file system")
	}
	return vfs.fs.AppendFile(path, data)
}

func (vfs *OverlayVFS) Remove(path tspath.RootedPath) error {
	if _, ok := vfs.virtualFile(path.AsString()); ok {
		panic("not implemented: cannot remove from overlay file system")
	}
	return vfs.fs.Remove(path)
}

// ResolveVirtualFile returns the exact VirtualFiles key and raw contents that
// supply path under OverlayVFS precedence (direct path, Windows drive-case
// alternate, then underlying Realpath).
func (vfs *OverlayVFS) ResolveVirtualFile(path string) (string, string, bool) {
	if len(vfs.VirtualFiles) == 0 {
		return "", "", false
	}
	if key, src, ok := vfs.ResolveDirectVirtualFile(path); ok {
		return key, src, true
	}
	return vfs.resolveRealpathVirtualFile(path)
}

func (vfs *OverlayVFS) resolveRealpathVirtualFile(path string) (string, string, bool) {
	rooted, ok := tspath.TryRootedPathFromAbsolute(path)
	if !ok {
		return "", "", false
	}
	realPath := vfs.fs.Realpath(rooted)
	if realPath == "" || realPath.AsString() == path {
		return "", "", false
	}
	return vfs.ResolveDirectVirtualFile(realPath.AsString())
}

// ResolveDirectVirtualFile checks exact and Windows drive-case keys in
// VirtualFiles without consulting the underlying filesystem's Realpath.
func (vfs *OverlayVFS) ResolveDirectVirtualFile(path string) (string, string, bool) {
	if len(vfs.VirtualFiles) == 0 {
		return "", "", false
	}
	if src, ok := vfs.VirtualFiles[path]; ok {
		return path, src, true
	}
	if alternatePath := alternateAbsoluteDrivePath(path); alternatePath != "" {
		if src, ok := vfs.VirtualFiles[alternatePath]; ok {
			return alternatePath, src, true
		}
	}
	return "", "", false
}

func (vfs *OverlayVFS) virtualFile(path string) (string, bool) {
	_, src, ok := vfs.ResolveVirtualFile(path)
	return src, ok
}

// directVirtualFile keeps the caller's map live and gives exact entries
// precedence. Drive aliases need no filesystem proof, including unsaved files.
func (vfs *OverlayVFS) directVirtualFile(path string) (string, bool) {
	_, src, ok := vfs.ResolveDirectVirtualFile(path)
	return src, ok
}

// alternateAbsoluteDrivePath lets raw overlay maps accept either spelling
// without copying mutable input maps or indexing aliases across generations.
func alternateAbsoluteDrivePath(path string) string {
	volume, suffix, ok := tspath.SplitVolumePath(path)
	if !ok || tspath.GetRootLength(path) <= len(volume) {
		return ""
	}
	if path[:len(volume)] == volume {
		volume = strings.ToUpper(volume) //nolint:forbidigo // SplitVolumePath returns an ASCII Windows drive volume.
	}
	return volume + suffix
}

func NewOverlayVFS(baseFS vfs.FS, virtualFiles map[string]string) vfs.FS {
	return NewTypedOverlayVFS(baseFS, virtualFiles)
}

func NewTypedOverlayVFS(baseFS vfs.FS, virtualFiles map[string]string) *OverlayVFS {
	return &OverlayVFS{
		fs:           baseFS,
		VirtualFiles: virtualFiles,
	}
}
