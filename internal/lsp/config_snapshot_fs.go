package lsp

import (
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// configSnapshotFS freezes path bases for one discovery transaction. Git source
// and marker observations are cached by the request-local Git reader instead.
type configSnapshotFS struct {
	vfs.FS
	mu               sync.Mutex
	realpathSnapshot map[string]tspath.RootedPath
	caseSensitive    bool
}

var (
	_ hostfs.AccessibleDirectoryEntriesFS       = (*configSnapshotFS)(nil)
	_ hostfs.CachedAccessibleDirectoryEntriesFS = (*configSnapshotFS)(nil)
	_ hostfs.OverlayProbeFS                     = (*configSnapshotFS)(nil)
)

func (fsys *configSnapshotFS) ProbeOverlay(probe hostfs.OverlayProbe) bool {
	return fsys != nil && probe.Has(fsys.FS)
}

func (fsys *configSnapshotFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) hostfs.AccessibleDirectoryEntries {
	if fsys == nil || fsys.FS == nil {
		return hostfs.AccessibleDirectoryEntries{}
	}
	return hostfs.GetAccessibleEntriesWithCompleteness(fsys.FS, path)
}

func (fsys *configSnapshotFS) CachedAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath, probe hostfs.CachedDirectoryEntriesProbe) (hostfs.AccessibleDirectoryEntries, bool) {
	if fsys == nil {
		return hostfs.AccessibleDirectoryEntries{}, false
	}
	return probe.Lookup(fsys.FS, path)
}

func newConfigSnapshotFS(fsys vfs.FS) *configSnapshotFS {
	caseSensitive := true
	if fsys != nil {
		caseSensitive = fsys.CaseSensitivity().IsCaseSensitive()
	}
	return &configSnapshotFS{
		FS:               fsys,
		realpathSnapshot: make(map[string]tspath.RootedPath),
		caseSensitive:    caseSensitive,
	}
}

// Realpath freezes normalized path lookups for this config evaluation. Cache
// identity follows the filesystem's case sensitivity so alternate casing
// cannot observe two physical generations on a case-insensitive filesystem.
// Target capture anchors leaf resolution in one physical parent. Owner
// selection, Git projection, and authored-base matching that follow it must
// agree on the config directory's identity throughout this transaction.
func (fsys *configSnapshotFS) Realpath(filePath tspath.RootedPath) tspath.RootedPath {
	if fsys == nil || fsys.FS == nil {
		return ""
	}
	key := fsys.snapshotKey(filePath.AsString())
	fsys.mu.Lock()
	defer fsys.mu.Unlock()
	if realPath, ok := fsys.realpathSnapshot[key]; ok {
		return realPath
	}
	realPath := fsys.FS.Realpath(filePath)
	fsys.realpathSnapshot[key] = realPath
	return realPath
}

func (fsys *configSnapshotFS) snapshotKey(filePath string) string {
	key := tspath.NormalizePath(filePath)
	if !fsys.caseSensitive {
		key = strings.ToLower(key)
	}
	return key
}
