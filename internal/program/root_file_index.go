package program

import (
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

// RootFileIndex identifies files selected directly by a parsed TypeScript
// config. Dependencies admitted only through imports, libraries, types, or
// project resolution are deliberately absent.
type RootFileIndex struct {
	fileNames       []string
	fsys            vfs.FS
	caseSensitivity tspath.CaseSensitivity
	exactRoots      map[string]struct{}
	canonicalOnce   sync.Once
	canonicalRoots  map[string]struct{}
}

func NewRootFileIndex(fileNames []string, fsys vfs.FS) *RootFileIndex {
	caseSensitivity := tspath.CaseSensitive
	if fsys != nil {
		caseSensitivity = fsys.CaseSensitivity()
	}
	exactRoots := make(map[string]struct{}, len(fileNames))
	for _, rootFileName := range fileNames {
		exactRoots[rootFilePathID(rootFileName, caseSensitivity)] = struct{}{}
	}
	return &RootFileIndex{
		fileNames:       append([]string(nil), fileNames...),
		fsys:            fsys,
		caseSensitivity: caseSensitivity,
		exactRoots:      exactRoots,
	}
}

func rootFilePathID(filePath string, caseSensitivity tspath.CaseSensitivity) string {
	normalized := tspath.NormalizePath(filePath)
	if rooted, ok := tspath.TryRootedPathFromAbsolute(normalized); ok {
		return caseSensitivity.PathKey(rooted).AsString()
	}
	return caseSensitivity.Canonicalize(normalized)
}

func rootFileCanonicalPathID(filePath string, fsys vfs.FS, caseSensitivity tspath.CaseSensitivity) string {
	filePath = tspath.NormalizePath(filePath)
	if fsys != nil {
		if rooted, ok := tspath.TryRootedPathFromAbsolute(filePath); ok {
			if realPath := fsys.Realpath(rooted); realPath != "" {
				filePath = tspath.NormalizePath(realPath.AsString())
			}
		}
	}
	return rootFilePathID(filePath, caseSensitivity)
}

// Contains reports whether fileName is a direct config root. canonicalFileName
// may carry an already-resolved physical identity; when omitted it is resolved
// only after exact lexical lookup misses.
func (index *RootFileIndex) Contains(fileName string, canonicalFileName string) bool {
	if index == nil || fileName == "" {
		return false
	}
	if _, ok := index.exactRoots[rootFilePathID(fileName, index.caseSensitivity)]; ok {
		return true
	}
	if index.fsys == nil {
		return false
	}
	index.canonicalOnce.Do(func() {
		index.canonicalRoots = make(map[string]struct{}, len(index.fileNames))
		for _, rootFileName := range index.fileNames {
			index.canonicalRoots[rootFileCanonicalPathID(
				rootFileName,
				index.fsys,
				index.caseSensitivity,
			)] = struct{}{}
		}
	})
	canonicalID := ""
	if canonicalFileName != "" {
		// Discovery already paid for this physical identity. Do not resolve it
		// again for every project probed during broad target binding.
		canonicalID = rootFilePathID(canonicalFileName, index.caseSensitivity)
	} else {
		canonicalID = rootFileCanonicalPathID(fileName, index.fsys, index.caseSensitivity)
	}
	_, ok := index.canonicalRoots[canonicalID]
	return ok
}
