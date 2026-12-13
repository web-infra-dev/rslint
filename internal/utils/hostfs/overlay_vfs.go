package hostfs

import (
	"io/fs"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/utils"
)

type OverlayVFS struct {
	fs           vfs.FS
	VirtualFiles map[string]string
}

var _ vfs.FS = (*OverlayVFS)(nil)

// Snapshot pins the virtual entries for a reader's lifetime. The base owns
// its own generation. Cloning the map shares the immutable strings.
func (f *OverlayVFS) Snapshot() *OverlayVFS {
	return NewTypedOverlayVFS(f.fs, maps.Clone(f.VirtualFiles))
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
	if _, ok := vfs.virtualFile(path.AsString()); ok {
		return true
	}
	return vfs.fs.FileExists(path)
}

// HasVirtualFile reports whether path resolves to an overlaid virtual file
// rather than the underlying filesystem.
func (vfs *OverlayVFS) HasVirtualFile(path string) bool {
	_, ok := vfs.virtualFile(path)
	return ok
}

func (vfs *OverlayVFS) ReadFile(path tspath.RootedFilePath) (contents string, ok bool) {
	if src, ok := vfs.virtualFile(path.AsString()); ok {
		return strings.TrimPrefix(src, utils.BOM), ok
	}
	return vfs.fs.ReadFile(path)
}

// ReadSourceBOM answers for content this overlay supplies; anything else is the
// underlying file system's to answer. See [BOMSource].
func (vfs *OverlayVFS) ReadSourceBOM(path string) (bool, error) {
	if src, ok := vfs.virtualFile(path); ok {
		return strings.HasPrefix(src, utils.BOM), nil
	}
	return utils.ReadSourceBOM(vfs.fs, path)
}

func (vfs *OverlayVFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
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

func (vfs *OverlayVFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) (result vfs.Entries) {
	result = vfs.fs.GetAccessibleEntries(path)
	var files, directories collections.Set[string]

	normalizedPath := tspath.NormalizePath(path.AsString())
	if !strings.HasSuffix(normalizedPath, "/") {
		normalizedPath = normalizedPath + "/"
	}
	alternatePath := alternateAbsoluteDrivePath(normalizedPath)

	for virtualFilePath := range vfs.VirtualFiles {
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

	result.Files = mergeOverlayEntries(result.Files, files, vfs.CaseSensitivity())
	result.Directories = mergeOverlayEntries(result.Directories, directories, vfs.CaseSensitivity())
	return result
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
// whose raw contents (including any leading UTF-8 utils.BOM) are already known.
func NewVirtualFileInfo(path string, rawContent string) vfs.FileInfo {
	return &overlayVFSFileInfo{
		name: path,
		size: int64(len(strings.TrimPrefix(rawContent, utils.BOM))),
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
		baseFS,
		virtualFiles,
	}
}
func NewOverlayVFSForFile(filePath string, source string) vfs.FS {
	virtualFiles := make(map[string]string, 1)
	virtualFiles[filePath] = source
	return &OverlayVFS{
		bundled.WrapFS(osvfs.FS()),
		virtualFiles,
	}
}
