package program

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/packagejson"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/programresolver"
	"github.com/web-infra-dev/rslint/internal/utils/sourcebom"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// RootUniverseOptions describes an immutable source-only root universe shared
// across streamed batch Programs constructed via NewFromRoots.
type RootUniverseOptions struct {
	RootFileNames    []string
	Host             compiler.CompilerHost
	CurrentDirectory string
	CompilerOptions  *core.CompilerOptions
	SingleThreaded   bool
	// GetAccessibleEntriesWithCompleteness, when non-nil, reads a directory's
	// entries along with whether the listing is complete enough to prove that
	// unlisted names are absent (for example, partial overlay listings over an
	// unreadable directory report complete == false).
	GetAccessibleEntriesWithCompleteness func(vfs.FS, tspath.RootedDirectoryPath) (vfs.Entries, bool)
}

type snapshotDirEntries struct {
	files       []string
	directories []string
}

type snapshotAliasResult struct {
	matchedName string
	found       bool
}

type snapshotLiveDirEntries struct {
	stat     fs.FileInfo
	canonSet map[string]struct{}
}

type snapshotDirListing struct {
	dir              tspath.RootedDirectoryPath
	entries          vfs.Entries
	files            map[string]struct{}
	dirs             map[string]struct{}
	authoritative    bool
	hasNonASCIIFiles bool
	hasNonASCIIDirs  bool

	aliasMu              sync.RWMutex
	fileAliases          map[string]snapshotAliasResult
	dirAliases           map[string]snapshotAliasResult
	fileCandidatesOnce   sync.Once
	fileCandidates       map[string][]string
	fileCandidatesBuilds atomic.Int32
	dirCandidatesOnce    sync.Once
	dirCandidates        map[string][]string
	dirCandidatesBuilds  atomic.Int32

	liveDirMu    sync.RWMutex
	liveDir      *snapshotLiveDirEntries
	liveDirReads atomic.Int32
}

type snapshotLookup uint8

const (
	snapshotUnknown snapshotLookup = iota
	snapshotPresent
	snapshotAbsent
)

type snapshotPathResolution struct {
	status      snapshotLookup
	capturedKey tspath.PathKey
}

type snapshotFileInfo struct {
	name string
	size int64
	mode fs.FileMode
}

var _ vfs.FileInfo = (*snapshotFileInfo)(nil)

func (fi *snapshotFileInfo) Name() string       { return fi.name }
func (fi *snapshotFileInfo) Size() int64        { return fi.size }
func (fi *snapshotFileInfo) Mode() fs.FileMode  { return fi.mode }
func (fi *snapshotFileInfo) ModTime() time.Time { return time.Time{} }
func (fi *snapshotFileInfo) IsDir() bool        { return fi.mode.IsDir() }
func (fi *snapshotFileInfo) Sys() any           { return nil }

// rootUniverseSnapshotFS overlays the captured immutable root files, their
// ancestor directory tree, and upfront directory listings onto the underlying
// VFS so module resolution and filesystem probes see a coherent directory view
// even if files or directories are edited, deleted, replaced by the opposite
// kind, or newly created mid-run between streamed batches.
type rootUniverseSnapshotFS struct {
	vfs.FS
	caseSensitivity  tspath.CaseSensitivity
	currentDirectory tspath.RootedDirectoryPath
	sourceByPath     map[tspath.PathKey]string
	bomByPath        map[tspath.PathKey]struct{}
	bomErrByPath     map[tspath.PathKey]error
	dirs             map[tspath.PathKey]struct{}
	dirEntries       map[tspath.PathKey]snapshotDirEntries
	dirListings      map[tspath.PathKey]*snapshotDirListing
	ancestorMu       sync.RWMutex
	ancestorEntries  map[tspath.PathKey]vfs.Entries
}

var (
	_ vfs.FS              = (*rootUniverseSnapshotFS)(nil)
	_ sourcebom.BOMSource = (*rootUniverseSnapshotFS)(nil)
)

func isAncestorOrEqual(ancestor, descendant string, cs tspath.CaseSensitivity) bool {
	if ancestor == "" || descendant == "" {
		return false
	}
	canonAncestor := cs.Canonicalize(tspath.RemoveTrailingDirectorySeparator(ancestor))
	canonDescendant := cs.Canonicalize(tspath.RemoveTrailingDirectorySeparator(descendant))
	if canonAncestor == canonDescendant {
		return true
	}
	if strings.HasSuffix(canonAncestor, "/") {
		return strings.HasPrefix(canonDescendant, canonAncestor)
	}
	return len(canonDescendant) > len(canonAncestor) &&
		strings.HasPrefix(canonDescendant, canonAncestor) &&
		canonDescendant[len(canonAncestor)] == '/'
}

func commonAncestorDir(a, b string, cs tspath.CaseSensitivity) string {
	cur := a
	for !isAncestorOrEqual(cur, b, cs) {
		parent := tspath.GetDirectoryPath(cur)
		if parent == "" || parent == cur {
			return cur
		}
		cur = parent
	}
	return cur
}

func computeSnapshotCeilings(
	rootFileNames []tspath.RootedFilePath,
	currentDirectory tspath.RootedDirectoryPath,
	cs tspath.CaseSensitivity,
) map[string]string {
	ceilings := make(map[string]string, 1)
	for _, fileName := range rootFileNames {
		dirStr := fileName.Directory().AsString()
		vol := cs.Canonicalize(dirStr[:tspath.GetRootLength(dirStr)])
		if existing, ok := ceilings[vol]; ok {
			ceilings[vol] = commonAncestorDir(existing, dirStr, cs)
		} else {
			ceilings[vol] = dirStr
		}
	}
	if cwdStr := currentDirectory.AsString(); cwdStr != "" && tspath.GetDirectoryPath(cwdStr) != cwdStr {
		vol := cs.Canonicalize(cwdStr[:tspath.GetRootLength(cwdStr)])
		if existing, ok := ceilings[vol]; ok && isAncestorOrEqual(cwdStr, existing, cs) {
			ceilings[vol] = cwdStr
		}
	}
	return ceilings
}

func newRootUniverseSnapshotFS(
	base vfs.FS,
	currentDirectory tspath.RootedDirectoryPath,
	rootFileNames []tspath.RootedFilePath,
	sourceByPath map[tspath.PathKey]string,
	bomByPath map[tspath.PathKey]struct{},
	bomErrByPath map[tspath.PathKey]error,
	singleThreaded bool,
	getAccessibleEntriesWithCompleteness func(vfs.FS, tspath.RootedDirectoryPath) (vfs.Entries, bool),
) *rootUniverseSnapshotFS {
	cs := base.CaseSensitivity()
	ceilings := computeSnapshotCeilings(rootFileNames, currentDirectory, cs)
	dirs := make(map[tspath.PathKey]struct{})
	dirEntries := make(map[tspath.PathKey]snapshotDirEntries)
	var snapshottedDirPaths []tspath.RootedDirectoryPath

	for _, fileName := range rootFileNames {
		dir := fileName.Directory()
		dirKey := cs.PathKey(dir.AsPath())
		entry := dirEntries[dirKey]
		entry.files = append(entry.files, tspath.GetBaseFileName(fileName.AsString()))
		dirEntries[dirKey] = entry

		cur := dir
		for {
			curKey := cs.PathKey(cur.AsPath())
			if _, exists := dirs[curKey]; exists {
				break
			}
			dirs[curKey] = struct{}{}
			curStr := cur.AsString()
			vol := cs.Canonicalize(curStr[:tspath.GetRootLength(curStr)])
			if cur == dir || (ceilings[vol] != "" && isAncestorOrEqual(ceilings[vol], curStr, cs)) {
				snapshottedDirPaths = append(snapshottedDirPaths, cur)
			}
			parent := tspath.GetDirectoryPath(curStr)
			if parent == "" || parent == curStr {
				break
			}
			childName := tspath.GetBaseFileName(curStr)
			parentRooted := tspath.RootedDirectoryPathFromNormalized(parent)
			parentKey := cs.PathKey(parentRooted.AsPath())
			if childName != "" {
				parentEntry := dirEntries[parentKey]
				parentEntry.directories = append(parentEntry.directories, childName)
				dirEntries[parentKey] = parentEntry
			}
			cur = parentRooted
		}
	}

	type rawDirListing struct {
		entries  vfs.Entries
		complete bool
	}
	rawListings := make([]rawDirListing, len(snapshottedDirPaths))
	readDir := func(index int) {
		dir := snapshottedDirPaths[index]
		if getAccessibleEntriesWithCompleteness != nil {
			entries, complete := getAccessibleEntriesWithCompleteness(base, dir)
			rawListings[index] = rawDirListing{entries: entries, complete: complete}
			return
		}
		entries := base.GetAccessibleEntries(dir)
		rawListings[index] = rawDirListing{
			entries:  entries,
			complete: len(entries.Files) > 0 || len(entries.Directories) > 0,
		}
	}
	workerCount := min(runtime.GOMAXPROCS(0), len(rawListings))
	if singleThreaded || workerCount < 2 {
		for index := range rawListings {
			readDir(index)
		}
	} else {
		var next atomic.Int64
		work := core.NewWorkGroup(0)
		for range workerCount {
			work.Queue(func() {
				for {
					index := int(next.Add(1) - 1)
					if index >= len(rawListings) {
						return
					}
					readDir(index)
				}
			})
		}
		work.RunAndWait()
	}

	dirListings := make(map[tspath.PathKey]*snapshotDirListing, len(snapshottedDirPaths))
	for i, dir := range snapshottedDirPaths {
		dirKey := cs.PathKey(dir.AsPath())
		baseListing := rawListings[i]
		baseEntries := baseListing.entries
		authoritative := baseListing.complete && (len(baseEntries.Files) > 0 || len(baseEntries.Directories) > 0)
		merged := mergeDirectoryEntries(baseEntries, dirEntries[dirKey], cs)
		listing := &snapshotDirListing{
			dir:           dir,
			entries:       merged,
			authoritative: authoritative,
		}
		if authoritative {
			if len(merged.Files) > 0 {
				listing.files = make(map[string]struct{}, len(merged.Files))
				for _, name := range merged.Files {
					listing.files[cs.Canonicalize(name)] = struct{}{}
					if !isASCII(name) {
						listing.hasNonASCIIFiles = true
					}
				}
			}
			if len(merged.Directories) > 0 {
				listing.dirs = make(map[string]struct{}, len(merged.Directories))
				for _, name := range merged.Directories {
					listing.dirs[cs.Canonicalize(name)] = struct{}{}
					if !isASCII(name) {
						listing.hasNonASCIIDirs = true
					}
				}
			}
		}
		dirListings[dirKey] = listing
		delete(dirEntries, dirKey)
	}
	if len(dirEntries) == 0 {
		dirEntries = nil
	}

	return &rootUniverseSnapshotFS{
		FS:               base,
		caseSensitivity:  cs,
		currentDirectory: currentDirectory,
		sourceByPath:     sourceByPath,
		bomByPath:        bomByPath,
		bomErrByPath:     bomErrByPath,
		dirs:             dirs,
		dirEntries:       dirEntries,
		dirListings:      dirListings,
	}
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

var unicodeCaseFolder = cases.Fold()

func foldCandidateKey(name string) string {
	if isASCII(name) {
		return strings.ToLower(name)
	}
	return norm.NFC.String(unicodeCaseFolder.String(norm.NFC.String(name)))
}

func sameVFSFileInfo(a, b vfs.FileInfo) bool {
	if a == nil || b == nil {
		return false
	}
	if os.SameFile(a, b) {
		return true
	}
	// Synthetic non-OS VFS implementations (Sys() == nil) represent equivalent
	// spellings by returning the same comparable FileInfo pointer.
	if a.Sys() != nil || b.Sys() != nil {
		return false
	}
	t := reflect.TypeOf(a)
	return t != nil && t.Kind() == reflect.Pointer && sameInterfaceValue(a, b)
}

func (s *rootUniverseSnapshotFS) loadFoldCandidates(listing *snapshotDirListing, wantDir bool) map[string][]string {
	if wantDir {
		listing.dirCandidatesOnce.Do(func() {
			listing.dirCandidatesBuilds.Add(1)
			computed := make(map[string][]string, len(listing.entries.Directories))
			for _, entryName := range listing.entries.Directories {
				key := foldCandidateKey(entryName)
				computed[key] = append(computed[key], entryName)
			}
			listing.dirCandidates = computed
		})
		return listing.dirCandidates
	}
	listing.fileCandidatesOnce.Do(func() {
		listing.fileCandidatesBuilds.Add(1)
		computed := make(map[string][]string, len(listing.entries.Files))
		for _, entryName := range listing.entries.Files {
			key := foldCandidateKey(entryName)
			computed[key] = append(computed[key], entryName)
		}
		listing.fileCandidates = computed
	})
	return listing.fileCandidates
}

func sameDirSnapshot(prev, curr fs.FileInfo) bool {
	return prev != nil && curr != nil &&
		os.SameFile(prev, curr) &&
		prev.Size() == curr.Size() &&
		prev.ModTime().Equal(curr.ModTime())
}

func (s *rootUniverseSnapshotFS) loadLiveDirEntries(listing *snapshotDirListing) (map[string]struct{}, bool) {
	nativeDir := filepath.FromSlash(listing.dir.AsString())
	dirStat, err := os.Stat(nativeDir)
	if err != nil || !dirStat.IsDir() {
		return nil, false
	}

	listing.liveDirMu.RLock()
	if listing.liveDir != nil && sameDirSnapshot(listing.liveDir.stat, dirStat) {
		canonSet := listing.liveDir.canonSet
		listing.liveDirMu.RUnlock()
		return canonSet, true
	}
	listing.liveDirMu.RUnlock()

	listing.liveDirMu.Lock()
	defer listing.liveDirMu.Unlock()
	if listing.liveDir != nil && sameDirSnapshot(listing.liveDir.stat, dirStat) {
		return listing.liveDir.canonSet, true
	}
	beforeStat, err := os.Stat(nativeDir)
	if err != nil || !beforeStat.IsDir() {
		return nil, false
	}
	entries, err := os.ReadDir(nativeDir)
	listing.liveDirReads.Add(1)
	if err != nil {
		return nil, false
	}
	canonSet := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		canonSet[s.caseSensitivity.Canonicalize(entry.Name())] = struct{}{}
	}
	listing.liveDir = &snapshotLiveDirEntries{
		stat:     beforeStat,
		canonSet: canonSet,
	}
	return canonSet, true
}

func (s *rootUniverseSnapshotFS) isLiveDistinctEntry(
	listing *snapshotDirListing,
	name string,
	wantDir bool,
	useOSLstat bool,
) bool {
	canonName := s.caseSensitivity.Canonicalize(name)
	if useOSLstat {
		canonSet, ok := s.loadLiveDirEntries(listing)
		if !ok {
			return false
		}
		_, exists := canonSet[canonName]
		return exists
	}
	live := s.FS.GetAccessibleEntries(listing.dir)
	var names []string
	if wantDir {
		names = live.Directories
	} else {
		names = live.Files
	}
	for _, entryName := range names {
		if s.caseSensitivity.Canonicalize(entryName) == canonName {
			return true
		}
	}
	return false
}

func (s *rootUniverseSnapshotFS) storeAliasResult(
	listing *snapshotDirListing,
	name string,
	wantDir bool,
	res snapshotAliasResult,
) {
	name = strings.Clone(name)
	listing.aliasMu.Lock()
	if wantDir {
		if listing.dirAliases == nil {
			listing.dirAliases = make(map[string]snapshotAliasResult)
		}
		listing.dirAliases[name] = res
	} else {
		if listing.fileAliases == nil {
			listing.fileAliases = make(map[string]snapshotAliasResult)
		}
		listing.fileAliases[name] = res
	}
	listing.aliasMu.Unlock()
}

func (s *rootUniverseSnapshotFS) resolveAliasedEntry(
	listing *snapshotDirListing,
	name string,
	wantDir bool,
) (string, bool) {
	if wantDir {
		if len(listing.entries.Directories) == 0 {
			return "", false
		}
		if !s.caseSensitivity.IsCaseSensitive() && isASCII(name) && !listing.hasNonASCIIDirs {
			return "", false
		}
	} else {
		if len(listing.entries.Files) == 0 {
			return "", false
		}
		if !s.caseSensitivity.IsCaseSensitive() && isASCII(name) && !listing.hasNonASCIIFiles {
			return "", false
		}
	}

	listing.aliasMu.RLock()
	var cached snapshotAliasResult
	var hasCached bool
	if wantDir {
		cached, hasCached = listing.dirAliases[name]
	} else {
		cached, hasCached = listing.fileAliases[name]
	}
	listing.aliasMu.RUnlock()
	if hasCached {
		return cached.matchedName, cached.found
	}

	var probePath tspath.RootedPath
	if wantDir {
		probePath = listing.dir.ResolveDirectory(name).AsPath()
	} else {
		probePath = listing.dir.ResolveFile(name).AsPath()
	}
	probeInfo := s.FS.Stat(probePath)
	if probeInfo == nil || probeInfo.IsDir() != wantDir {
		return "", false
	}

	candidates := s.loadFoldCandidates(listing, wantDir)[foldCandidateKey(name)]
	if len(candidates) == 0 {
		s.storeAliasResult(listing, name, wantDir, snapshotAliasResult{})
		return "", false
	}

	var (
		probeLstat     fs.FileInfo
		useOSLstat     bool
		probeIsSymlink bool
	)
	if probeInfo.Sys() != nil {
		nativeProbe := filepath.FromSlash(probePath.AsString())
		if lstatInfo, err := os.Lstat(nativeProbe); err == nil {
			hostMatchesProbe := false
			if lstatInfo.Mode()&fs.ModeSymlink == 0 {
				hostMatchesProbe = os.SameFile(lstatInfo, probeInfo)
			} else if statInfo, statErr := os.Stat(nativeProbe); statErr == nil {
				hostMatchesProbe = os.SameFile(statInfo, probeInfo)
			}
			if hostMatchesProbe {
				probeLstat = lstatInfo
				useOSLstat = true
				probeIsSymlink = lstatInfo.Mode()&fs.ModeSymlink != 0
			}
		}
	}

	var res snapshotAliasResult
	if useOSLstat {
		for _, candName := range candidates {
			var candPath tspath.RootedPath
			if wantDir {
				candPath = listing.dir.ResolveDirectory(candName).AsPath()
			} else {
				candPath = listing.dir.ResolveFile(candName).AsPath()
			}
			candLstat, err := os.Lstat(filepath.FromSlash(candPath.AsString()))
			if err != nil || !os.SameFile(probeLstat, candLstat) {
				continue
			}
			if (!wantDir || probeIsSymlink) && !isSingleHardLink(probeLstat) &&
				s.isLiveDistinctEntry(listing, name, wantDir, true) {
				break
			}
			res = snapshotAliasResult{
				matchedName: candName,
				found:       true,
			}
			break
		}
	} else {
		var checkedRealpath bool
		dirReal := s.FS.Realpath(listing.dir.AsPath())
		probeReal := s.FS.Realpath(probePath)
		if dirReal != "" && probeReal != "" {
			checkedRealpath = true
			dirRealDir := tspath.RootedDirectoryPathFromNormalized(dirReal.AsString())
			var expected tspath.RootedPath
			if wantDir {
				expected = dirRealDir.ResolveDirectory(name).AsPath()
			} else {
				expected = dirRealDir.ResolveFile(name).AsPath()
			}
			probeIsSymlink = s.caseSensitivity.PathKey(expected) != s.caseSensitivity.PathKey(probeReal)
		}

		checkedLiveDistinct := false
		for _, candName := range candidates {
			var candPath tspath.RootedPath
			if wantDir {
				candPath = listing.dir.ResolveDirectory(candName).AsPath()
			} else {
				candPath = listing.dir.ResolveFile(candName).AsPath()
			}
			candInfo := s.FS.Stat(candPath)
			if candInfo == nil || candInfo.IsDir() != wantDir || !sameVFSFileInfo(probeInfo, candInfo) {
				continue
			}
			if !checkedLiveDistinct {
				checkedLiveDistinct = true
				if s.isLiveDistinctEntry(listing, name, wantDir, false) {
					break
				}
			}
			if checkedRealpath && listing.entries.Symlinks != nil {
				_, isSym := listing.entries.Symlinks[candName]
				if isSym != probeIsSymlink {
					continue
				}
			}
			res = snapshotAliasResult{
				matchedName: candName,
				found:       true,
			}
			break
		}
	}

	s.storeAliasResult(listing, name, wantDir, res)
	return res.matchedName, res.found
}

func (s *rootUniverseSnapshotFS) resolveSnapshotPath(path tspath.RootedPath, wantDir bool) snapshotPathResolution {
	pathStr := tspath.RemoveTrailingDirectorySeparator(path.AsString())
	remapped := false
	for {
		parentStr := tspath.GetDirectoryPath(pathStr)
		if parentStr == "" || parentStr == pathStr {
			return snapshotPathResolution{status: snapshotUnknown}
		}
		parentKey := s.caseSensitivity.PathKey(tspath.RootedDirectoryPathFromNormalized(parentStr).AsPath())
		if listing, ok := s.dirListings[parentKey]; ok {
			if !listing.authoritative {
				return snapshotPathResolution{status: snapshotUnknown}
			}
			name := tspath.GetBaseFileName(pathStr)
			canon := s.caseSensitivity.Canonicalize(name)
			if wantDir {
				if _, present := listing.dirs[canon]; present {
					var capturedKey tspath.PathKey
					if remapped {
						capturedKey = s.caseSensitivity.PathKey(tspath.RootedPathFromNormalized(pathStr))
					}
					return snapshotPathResolution{status: snapshotPresent, capturedKey: capturedKey}
				}
			} else {
				if _, present := listing.files[canon]; present {
					var capturedKey tspath.PathKey
					if remapped {
						capturedKey = s.caseSensitivity.PathKey(tspath.RootedPathFromNormalized(pathStr))
					}
					return snapshotPathResolution{status: snapshotPresent, capturedKey: capturedKey}
				}
			}
			matchedName, matched := s.resolveAliasedEntry(listing, name, wantDir)
			if !matched {
				return snapshotPathResolution{status: snapshotAbsent}
			}
			var canonicalPath tspath.RootedPath
			if wantDir {
				canonicalPath = listing.dir.ResolveDirectory(matchedName).AsPath()
			} else {
				canonicalPath = listing.dir.ResolveFile(matchedName).AsPath()
			}
			return snapshotPathResolution{
				status:      snapshotPresent,
				capturedKey: s.caseSensitivity.PathKey(canonicalPath),
			}
		}

		curStr := parentStr
		advanced := false
		for {
			ancStr := tspath.GetDirectoryPath(curStr)
			if ancStr == "" || ancStr == curStr {
				return snapshotPathResolution{status: snapshotUnknown}
			}
			ancKey := s.caseSensitivity.PathKey(tspath.RootedDirectoryPathFromNormalized(ancStr).AsPath())
			if listing, ok := s.dirListings[ancKey]; ok {
				if !listing.authoritative {
					return snapshotPathResolution{status: snapshotUnknown}
				}
				childName := tspath.GetBaseFileName(curStr)
				childCanon := s.caseSensitivity.Canonicalize(childName)
				if _, present := listing.dirs[childCanon]; present {
					return snapshotPathResolution{status: snapshotUnknown}
				}
				matchedDir, matched := s.resolveAliasedEntry(listing, childName, true)
				if !matched {
					return snapshotPathResolution{status: snapshotAbsent}
				}
				if matchedDir == childName {
					return snapshotPathResolution{status: snapshotUnknown}
				}
				remappedStr := listing.dir.ResolveDirectory(matchedDir).AsString() + pathStr[len(curStr):]
				remappedKey := s.caseSensitivity.PathKey(tspath.RootedPathFromNormalized(remappedStr))
				if wantDir {
					if _, ok := s.dirs[remappedKey]; ok {
						return snapshotPathResolution{status: snapshotPresent, capturedKey: remappedKey}
					}
					if _, ok := s.sourceByPath[remappedKey]; ok {
						return snapshotPathResolution{status: snapshotAbsent}
					}
				} else {
					if _, ok := s.sourceByPath[remappedKey]; ok {
						return snapshotPathResolution{status: snapshotPresent, capturedKey: remappedKey}
					}
					if _, ok := s.dirs[remappedKey]; ok {
						return snapshotPathResolution{status: snapshotAbsent}
					}
				}
				pathStr = remappedStr
				remapped = true
				advanced = true
				break
			}
			curStr = ancStr
		}
		if !advanced {
			return snapshotPathResolution{status: snapshotUnknown}
		}
	}
}

func (s *rootUniverseSnapshotFS) FileExists(path tspath.RootedFilePath) bool {
	key := s.caseSensitivity.PathKey(path.AsPath())
	if _, ok := s.sourceByPath[key]; ok {
		return true
	}
	if _, ok := s.dirs[key]; ok {
		return false
	}
	switch s.resolveSnapshotPath(path.AsPath(), false).status {
	case snapshotPresent:
		return true
	case snapshotAbsent:
		return false
	default:
		return s.FS.FileExists(path)
	}
}

func (s *rootUniverseSnapshotFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	key := s.caseSensitivity.PathKey(path.AsPath())
	if text, ok := s.sourceByPath[key]; ok {
		return text, true
	}
	if _, ok := s.dirs[key]; ok {
		return "", false
	}
	fileRes := s.resolveSnapshotPath(path.AsPath(), false)
	if fileRes.status == snapshotAbsent {
		return "", false
	}
	if fileRes.capturedKey != "" {
		if text, ok := s.sourceByPath[fileRes.capturedKey]; ok {
			return text, true
		}
		if _, ok := s.dirs[fileRes.capturedKey]; ok {
			return "", false
		}
	}
	return s.FS.ReadFile(path)
}

func (s *rootUniverseSnapshotFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	key := s.caseSensitivity.PathKey(path.AsPath())
	if _, ok := s.dirs[key]; ok {
		return true
	}
	if _, ok := s.sourceByPath[key]; ok {
		return false
	}
	switch s.resolveSnapshotPath(path.AsPath(), true).status {
	case snapshotPresent:
		return true
	case snapshotAbsent:
		return false
	default:
		return s.FS.DirectoryExists(path)
	}
}

func (s *rootUniverseSnapshotFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	key := s.caseSensitivity.PathKey(path)
	if text, ok := s.sourceByPath[key]; ok {
		return &snapshotFileInfo{
			name: tspath.GetBaseFileName(path.AsString()),
			size: int64(len(text)),
		}
	}
	if _, ok := s.dirs[key]; ok {
		if info := s.FS.Stat(path); info != nil && info.IsDir() {
			return info
		}
		name := tspath.GetBaseFileName(path.AsString())
		if name == "" {
			name = path.AsString()
		}
		return &snapshotFileInfo{
			name: name,
			mode: fs.ModeDir,
		}
	}
	fileRes := s.resolveSnapshotPath(path, false)
	if fileRes.capturedKey != "" {
		if text, ok := s.sourceByPath[fileRes.capturedKey]; ok {
			return &snapshotFileInfo{
				name: tspath.GetBaseFileName(path.AsString()),
				size: int64(len(text)),
			}
		}
	}
	dirRes := s.resolveSnapshotPath(path, true)
	if dirRes.capturedKey != "" {
		if _, ok := s.dirs[dirRes.capturedKey]; ok {
			if info := s.FS.Stat(path); info != nil && info.IsDir() {
				return info
			}
			name := tspath.GetBaseFileName(path.AsString())
			if name == "" {
				name = path.AsString()
			}
			return &snapshotFileInfo{
				name: name,
				mode: fs.ModeDir,
			}
		}
	}
	if fileRes.status == snapshotAbsent && dirRes.status == snapshotAbsent {
		return nil
	}
	info := s.FS.Stat(path)
	if info != nil {
		if info.IsDir() && dirRes.status == snapshotAbsent {
			return nil
		}
		if !info.IsDir() && fileRes.status == snapshotAbsent {
			return nil
		}
	}
	return info
}

func (s *rootUniverseSnapshotFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	key := s.caseSensitivity.PathKey(path.AsPath())
	if _, ok := s.sourceByPath[key]; ok {
		return vfs.Entries{}
	}
	if listing, ok := s.dirListings[key]; ok {
		return listing.entries
	}
	if added, ok := s.dirEntries[key]; ok {
		s.ancestorMu.RLock()
		cached, found := s.ancestorEntries[key]
		s.ancestorMu.RUnlock()
		if found {
			return cached
		}
		merged := mergeDirectoryEntries(s.FS.GetAccessibleEntries(path), added, s.caseSensitivity)
		s.ancestorMu.Lock()
		if existing, exists := s.ancestorEntries[key]; exists {
			s.ancestorMu.Unlock()
			return existing
		}
		if s.ancestorEntries == nil {
			s.ancestorEntries = make(map[tspath.PathKey]vfs.Entries)
		}
		s.ancestorEntries[tspath.PathKey(strings.Clone(string(key)))] = merged
		s.ancestorMu.Unlock()
		return merged
	}
	dirRes := s.resolveSnapshotPath(path.AsPath(), true)
	if dirRes.capturedKey != "" {
		if listing, ok := s.dirListings[dirRes.capturedKey]; ok {
			return listing.entries
		}
		if _, ok := s.sourceByPath[dirRes.capturedKey]; ok {
			return vfs.Entries{}
		}
	}
	if dirRes.status == snapshotAbsent {
		return vfs.Entries{}
	}
	return s.FS.GetAccessibleEntries(path)
}

func (s *rootUniverseSnapshotFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	key := s.caseSensitivity.PathKey(path)
	if _, ok := s.sourceByPath[key]; ok {
		if realPath := s.FS.Realpath(path); realPath != "" {
			return realPath
		}
		return path
	}
	if _, ok := s.dirs[key]; ok {
		if realPath := s.FS.Realpath(path); realPath != "" {
			return realPath
		}
		return path
	}
	fileRes := s.resolveSnapshotPath(path, false)
	if fileRes.capturedKey != "" {
		if realPath := s.FS.Realpath(path); realPath != "" {
			return realPath
		}
		return path
	}
	dirRes := s.resolveSnapshotPath(path, true)
	if fileRes.status == snapshotAbsent && dirRes.status == snapshotAbsent {
		return path
	}
	if dirRes.capturedKey != "" {
		if realPath := s.FS.Realpath(path); realPath != "" {
			return realPath
		}
		return path
	}
	return s.FS.Realpath(path)
}

func (s *rootUniverseSnapshotFS) ReadSourceBOM(path string) (bool, error) {
	if path == "" {
		return sourcebom.ReadSourceBOM(s.FS, path)
	}
	rooted := tspath.ToRootedPath(path, s.currentDirectory)
	key := s.caseSensitivity.PathKey(rooted)
	if _, ok := s.sourceByPath[key]; ok {
		if err, hasErr := s.bomErrByPath[key]; hasErr {
			return false, err
		}
		_, hasBOM := s.bomByPath[key]
		return hasBOM, nil
	}
	if _, ok := s.dirs[key]; ok {
		return false, nil
	}
	fileRes := s.resolveSnapshotPath(rooted, false)
	if fileRes.status == snapshotAbsent {
		return false, nil
	}
	if fileRes.capturedKey != "" {
		if _, ok := s.sourceByPath[fileRes.capturedKey]; ok {
			if err, hasErr := s.bomErrByPath[fileRes.capturedKey]; hasErr {
				return false, err
			}
			_, hasBOM := s.bomByPath[fileRes.capturedKey]
			return hasBOM, nil
		}
		if _, ok := s.dirs[fileRes.capturedKey]; ok {
			return false, nil
		}
	}
	return sourcebom.ReadSourceBOM(s.FS, path)
}

func mergeDirectoryEntries(result vfs.Entries, added snapshotDirEntries, cs tspath.CaseSensitivity) vfs.Entries {
	var removed []string
	result.Files, removed = filterSnapshotConflicts(result.Files, added.directories, cs, removed)
	result.Directories, removed = filterSnapshotConflicts(result.Directories, added.files, cs, removed)
	if len(removed) > 0 && len(result.Symlinks) > 0 {
		var cloned map[string]struct{}
		for _, name := range removed {
			if _, exists := result.Symlinks[name]; exists {
				if cloned == nil {
					cloned = maps.Clone(result.Symlinks)
				}
				delete(cloned, name)
			}
		}
		if cloned != nil {
			result.Symlinks = cloned
		}
	}
	result.Files = mergeSnapshotEntries(result.Files, added.files, cs)
	result.Directories = mergeSnapshotEntries(result.Directories, added.directories, cs)
	return result
}

func filterSnapshotConflicts(
	base []string,
	conflicts []string,
	cs tspath.CaseSensitivity,
	removed []string,
) ([]string, []string) {
	if len(base) == 0 || len(conflicts) == 0 {
		return base, removed
	}
	conflictSet := make(map[string]struct{}, len(conflicts))
	for _, name := range conflicts {
		conflictSet[cs.Canonicalize(name)] = struct{}{}
	}
	var filtered []string
	for i, name := range base {
		if _, clash := conflictSet[cs.Canonicalize(name)]; clash {
			if filtered == nil {
				filtered = make([]string, 0, len(base)-1)
				filtered = append(filtered, base[:i]...)
			}
			removed = append(removed, name)
			continue
		}
		if filtered != nil {
			filtered = append(filtered, name)
		}
	}
	if filtered != nil {
		return filtered, removed
	}
	return base, removed
}

func mergeSnapshotEntries(base []string, added []string, cs tspath.CaseSensitivity) []string {
	if len(added) == 0 {
		return base
	}
	var missing []string
	if len(base) == 0 {
		missing = added
	} else {
		seen := make(map[string]struct{}, len(base))
		for _, name := range base {
			seen[cs.Canonicalize(name)] = struct{}{}
		}
		for _, name := range added {
			if _, ok := seen[cs.Canonicalize(name)]; !ok {
				missing = append(missing, name)
			}
		}
		if len(missing) == 0 {
			return base
		}
	}
	entries := append(slices.Clip(base), missing...)
	slices.Sort(entries)
	return entries
}

type rootUniverseSnapshotHost struct {
	compiler.CompilerHost
	fs               *rootUniverseSnapshotFS
	currentDirectory tspath.RootedDirectoryPath
}

func (h *rootUniverseSnapshotHost) FS() vfs.FS {
	return h.fs
}

func (h *rootUniverseSnapshotHost) GetCurrentDirectory() tspath.RootedDirectoryPath {
	return h.currentDirectory
}

func (h *rootUniverseSnapshotHost) GetSourceFile(opts ast.SourceFileParseOptions) *ast.SourceFile {
	if text, ok := h.fs.sourceByPath[opts.PathKey]; ok {
		return parser.ParseSourceFile(opts, text, core.EnsureScriptKindFromFileName(opts.FileName))
	}
	return h.CompilerHost.GetSourceFile(opts)
}

// RootUniverse holds one coherent immutable raw-text snapshot, file membership,
// module resolver, and AST-free derived caches shared across streamed
// source-only root batches. It never retains batch *Program handles or
// *ast.SourceFile references.
type RootUniverse struct {
	callerHost       compiler.CompilerHost
	snapshotHost     compiler.CompilerHost
	fs               vfs.FS
	currentDirectory tspath.RootedDirectoryPath
	options          *core.CompilerOptions
	resolver         programresolver.ProgramModuleResolver
	files            []ModuleFileIdentity
	fileByPath       map[tspath.PathKey]tspath.RootedFilePath
	cache            *derivedCache
}

func newProgramResolver(opts module.ResolverOptions) programresolver.ProgramModuleResolver {
	return programresolver.NewProgramModuleResolverWithScope(opts)
}

// NewRootUniverse validates, normalizes, and captures one immutable raw UTF-8
// source-text snapshot of the complete source-only root set, failing upfront
// if any root cannot be read (matching monolithic NewFromRoots). Batch Programs
// constructed against the returned universe parse and bind only their own root
// slice from this coherent snapshot without retaining sibling ASTs.
func NewRootUniverse(opts RootUniverseOptions) (*RootUniverse, error) {
	if isNilInterface(opts.Host) {
		return nil, errors.New("program: root universe requires a compiler host")
	}
	if opts.CompilerOptions == nil {
		return nil, errors.New("program: root universe requires compiler options")
	}
	fs := opts.Host.FS()
	if isNilInterface(fs) {
		return nil, errors.New("program: root universe requires a filesystem")
	}
	currentDirectory := resolveRootCurrentDirectory(opts.CurrentDirectory, opts.Host, opts.RootFileNames)
	rootFileNames, err := normalizeRootFileNames(opts.RootFileNames, currentDirectory, fs)
	if err != nil {
		return nil, err
	}

	readSource := fs.ReadFile
	if reader, ok := opts.Host.(interface {
		ReadSourceText(path tspath.RootedFilePath) (string, bool)
	}); ok {
		readSource = reader.ReadSourceText
	}

	type rootReadResult struct {
		text   string
		ok     bool
		hasBOM bool
		bomErr error
	}
	reads := make([]rootReadResult, len(rootFileNames))
	readOne := func(index int) {
		rootFile := rootFileNames[index]
		text, ok := readSource(rootFile)
		if !ok {
			return
		}
		hasBOM, bomErr := sourcebom.ReadSourceBOM(fs, rootFile.AsString())
		reads[index] = rootReadResult{
			text:   text,
			ok:     true,
			hasBOM: hasBOM,
			bomErr: bomErr,
		}
	}
	workerCount := min(runtime.GOMAXPROCS(0), len(reads))
	if opts.SingleThreaded || workerCount < 2 {
		for index := range reads {
			readOne(index)
		}
	} else {
		var next atomic.Int64
		work := core.NewWorkGroup(0)
		for range workerCount {
			work.Queue(func() {
				for {
					index := int(next.Add(1) - 1)
					if index >= len(reads) {
						return
					}
					readOne(index)
				}
			})
		}
		work.RunAndWait()
	}
	for index, res := range reads {
		if !res.ok {
			return nil, fmt.Errorf("program: could not read root %q", rootFileNames[index])
		}
	}

	cs := fs.CaseSensitivity()
	files := make([]ModuleFileIdentity, len(rootFileNames))
	fileByPath := make(map[tspath.PathKey]tspath.RootedFilePath, len(rootFileNames))
	sourceByPath := make(map[tspath.PathKey]string, len(rootFileNames))
	var bomByPath map[tspath.PathKey]struct{}
	var bomErrByPath map[tspath.PathKey]error
	for i, absolute := range rootFileNames {
		pathKey := cs.PathKey(absolute.AsPath())
		files[i] = ModuleFileIdentity{
			PathKey:  pathKey,
			FileName: absolute.AsString(),
		}
		fileByPath[pathKey] = absolute
		sourceByPath[pathKey] = reads[i].text
		if reads[i].bomErr != nil {
			if bomErrByPath == nil {
				bomErrByPath = make(map[tspath.PathKey]error)
			}
			bomErrByPath[pathKey] = reads[i].bomErr
		} else if reads[i].hasBOM {
			if bomByPath == nil {
				bomByPath = make(map[tspath.PathKey]struct{})
			}
			bomByPath[pathKey] = struct{}{}
		}
	}

	snapshotFS := newRootUniverseSnapshotFS(
		fs,
		currentDirectory,
		rootFileNames,
		sourceByPath,
		bomByPath,
		bomErrByPath,
		opts.SingleThreaded,
		opts.GetAccessibleEntriesWithCompleteness,
	)
	snapshotHost := &rootUniverseSnapshotHost{
		CompilerHost:     opts.Host,
		fs:               snapshotFS,
		currentDirectory: currentDirectory,
	}
	clonedOptions := CloneCompilerOptions(opts.CompilerOptions)
	return &RootUniverse{
		callerHost:       opts.Host,
		snapshotHost:     snapshotHost,
		fs:               snapshotFS,
		currentDirectory: currentDirectory,
		options:          clonedOptions,
		resolver: newProgramResolver(module.ResolverOptions{
			Host:            &parsedResolutionHost{fs: snapshotFS, currentDirectory: currentDirectory},
			CompilerOptions: clonedOptions,
		}),
		files:      files,
		fileByPath: fileByPath,
		cache:      &derivedCache{},
	}, nil
}

func (u *RootUniverse) sourceFileMetaData(fileName tspath.RootedFilePath) ast.SourceFileMetaData {
	return sourceFileMetaDataFor(u.resolver, u.options, fileName)
}

func (u *RootUniverse) transientFileView(path tspath.PathKey) (UniverseFileView, bool) {
	fileName, ok := u.fileByPath[path]
	if !ok {
		return UniverseFileView{}, false
	}
	metadata := u.sourceFileMetaData(fileName)
	file := u.snapshotHost.GetSourceFile(ast.SourceFileParseOptions{
		FileName:                       fileName,
		PathKey:                        path,
		ExternalModuleIndicatorOptions: ast.GetExternalModuleIndicatorOptions(fileName, u.options, metadata),
	})
	if file == nil {
		return UniverseFileView{}, false
	}
	hasSyntaxErr := hasSyntacticDiagnosticsFor(file, u.options)
	return UniverseFileView{
		File:                    file,
		PathKey:                 file.PathKey(),
		Metadata:                metadata,
		HasSyntacticDiagnostics: hasSyntaxErr,
		ResolutionMode: func(specifier *ast.StringLiteralLike) core.ResolutionMode {
			if specifier == nil || !ast.IsStringLiteralLike(specifier) {
				return core.ResolutionModeNone
			}
			baseMode := compiler.GetModeForUsageLocation(file.FileName(), metadata, specifier, u.options)
			return resolutionModeFor(specifier, baseMode)
		},
	}, true
}

// SharedResolverOptions describes a concurrency-safe, AST-free module resolver
// shared across sibling source-only root Programs built against the same
// filesystem, current directory, and compiler options when RootUniverse is not
// required.
type SharedResolverOptions struct {
	FS               vfs.FS
	CurrentDirectory string
	CompilerOptions  *core.CompilerOptions
}

// SharedResolver holds a validated, concurrency-safe module resolver
// (moduleResolutionCache + packageJsonInfoCache) shared across sibling
// streamed source-only batch Programs. It never retains *Program handles,
// *ast.SourceFile nodes, CompilerHosts, or raw source buffers.
type SharedResolver struct {
	fs               vfs.FS
	currentDirectory tspath.RootedDirectoryPath
	options          *core.CompilerOptions
	resolver         programresolver.ProgramModuleResolver
}

// EqualCompilerOptions reports whether r was constructed with compiler options
// equal to options.
func (r *SharedResolver) EqualCompilerOptions(options *core.CompilerOptions) bool {
	return r != nil && options != nil && options.Equals(r.options)
}

// NewSharedResolver constructs a concurrency-safe module resolver that can be
// reused across sibling non-universe NewFromRoots batches sharing the same
// filesystem, rooted current directory, and compiler options.
func NewSharedResolver(opts SharedResolverOptions) (*SharedResolver, error) {
	if isNilInterface(opts.FS) {
		return nil, errors.New("program: shared resolver requires a filesystem")
	}
	if !isComparableInterfaceValue(opts.FS) {
		return nil, errors.New("program: shared resolver requires a comparable filesystem")
	}
	if opts.CompilerOptions == nil {
		return nil, errors.New("program: shared resolver requires compiler options")
	}
	currentDirectory, ok := tryToRootedDirectoryPath(opts.CurrentDirectory, "")
	if !ok {
		return nil, errors.New("program: shared resolver requires an absolute current directory")
	}
	clonedOptions := CloneCompilerOptions(opts.CompilerOptions)
	return &SharedResolver{
		fs:               opts.FS,
		currentDirectory: currentDirectory,
		options:          clonedOptions,
		resolver: newProgramResolver(module.ResolverOptions{
			Host:            &parsedResolutionHost{fs: opts.FS, currentDirectory: currentDirectory},
			CompilerOptions: clonedOptions,
		}),
	}, nil
}

// RootOptions describes one parser/binder-built source universe.
// RootFileNames are parsed exactly; imports may resolve to paths, but the
// source Program does not recursively materialize an import closure.
type RootOptions struct {
	RootFileNames    []string
	Host             compiler.CompilerHost
	CurrentDirectory string
	CompilerOptions  *core.CompilerOptions
	SingleThreaded   bool
	// Universe optionally binds this batch Program to a shared immutable
	// RootUniverse so cross-file universe queries span the complete root set
	// while keeping only this batch's ASTs resident in memory.
	Universe *RootUniverse
	// SharedResolver optionally shares one concurrency-safe module resolver
	// (moduleResolutionCache + packageJsonInfoCache) across sibling streamed
	// non-universe batches with matching filesystem, current directory, and
	// compiler options. Cannot be combined with Universe.
	SharedResolver *SharedResolver
	// KnownRootPaths optionally supplies normalized root filenames for sibling
	// non-cross-file batches (when Universe is nil) so relative .mjs/.mts->.ts
	// fallback resolution matches monolithic LoadCLI without retaining source text.
	KnownRootPaths map[tspath.PathKey]string
	// LazyModuleResolution defers per-file direct import and string-literal
	// module-augmentation resolution until first query instead of resolving
	// eagerly during NewFromRoots. Callers must only enable this when the
	// supplied filesystem view is immutable for the lifetime of the Program
	// (such as an in-memory snapshot or overlay that is never mutated after
	// construction), so published Programs never resolve against a later
	// filesystem state.
	LazyModuleResolution bool
	// SkipBinding omits binder.BindSourceFile during NewFromRoots so pure
	// syntax/ESTree consumers (such as source-only batches with zero native Go
	// rules and no type checking) avoid building binder symbol tables and
	// control-flow graphs. Callers must only enable this when no native Go
	// rules and no type checking will run on the returned Program. Cannot be
	// combined with Universe. Parser-populated node.Parent pointers and
	// syntactic diagnostics remain identical; hosts that share bound ASTs
	// across callers (such as ParseCache) may still return bound files.
	SkipBinding bool
}

type parsedResolutionHost struct {
	fs               vfs.FS
	currentDirectory tspath.RootedDirectoryPath
}

func (h *parsedResolutionHost) FS() vfs.FS { return h.fs }
func (h *parsedResolutionHost) GetCurrentDirectory() tspath.RootedDirectoryPath {
	return h.currentDirectory
}

func resolveRootCurrentDirectory(explicit string, host compiler.CompilerHost, rootFileNames []string) tspath.RootedDirectoryPath {
	if explicit != "" {
		if dir, ok := tryToRootedDirectoryPath(explicit, ""); ok {
			return dir
		}
	}
	if h, ok := host.(interface {
		GetCurrentDirectory() tspath.RootedDirectoryPath
	}); ok {
		if dir := h.GetCurrentDirectory(); dir != "" {
			return dir
		}
	}
	if h, ok := host.(interface{ GetCurrentDirectory() string }); ok {
		if raw := h.GetCurrentDirectory(); raw != "" {
			if dir, ok := tryToRootedDirectoryPath(raw, ""); ok {
				return dir
			}
		}
	}
	for _, root := range rootFileNames {
		if file, ok := tspath.TryRootedFilePathFromAbsolute(root); ok {
			return file.Directory()
		}
	}
	return tspath.RootedDirectoryPathFromNormalized("/")
}

// SourceOnlyCompilerOptions returns fresh settings for already-selected gap
// roots. CLI root parsing and CLI/API/LSP compiler compatibility construction
// share this syntax and module-resolution policy. Imports may resolve to paths,
// but neither dependencies nor default libraries extend the root universe.
// Hosts, root admission, scheduling and generation lifetimes belong to callers;
// these settings do not decide the Program facade's checker capability.
func SourceOnlyCompilerOptions() *core.CompilerOptions {
	return &core.CompilerOptions{
		Target:    core.ScriptTargetESNext,
		Module:    core.ModuleKindESNext,
		Jsx:       core.JsxEmitPreserve,
		AllowJs:   core.TSTrue,
		NoLib:     core.TSTrue,
		NoResolve: core.TSTrue,
	}
}

type parsedRedirect struct {
	redirect   module.ResolvedProjectReference
	sourcePath string
}

type lazyResolvedModuleEntry struct {
	once    sync.Once
	modules module.ModeAwareCache[*module.ResolvedModule]
}

type recordedModuleResolutionKey struct {
	containingDirectory tspath.RootedDirectoryPath
	moduleName          string
	resolutionMode      core.ResolutionMode
	redirectConfigName  tspath.RootedFilePath
}

func redirectConfigName(redirect module.ResolvedProjectReference) tspath.RootedFilePath {
	if redirect == nil {
		return ""
	}
	return redirect.ConfigName()
}

type parsedBackend struct {
	host                          compiler.CompilerHost
	fs                            vfs.FS
	projectRefDts                 *projectReferenceDtsData
	resolutionFSOnce              sync.Once
	resFS                         vfs.FS
	currentDirectory              tspath.RootedDirectoryPath
	options                       *core.CompilerOptions
	contentMappers                *module.ContentMapperResolution
	resolver                      programresolver.ProgramModuleResolver
	sharedResolver                bool
	lazyModuleResolution          bool
	universe                      *RootUniverse
	knownRootPaths                map[tspath.PathKey]string
	files                         []*ast.SourceFile
	metadataByPath                map[tspath.PathKey]ast.SourceFileMetaData
	sourcesByPath                 map[tspath.PathKey]*ast.SourceFile
	defaultLibPaths               map[tspath.PathKey]struct{}
	redirectsByPath               map[tspath.PathKey]parsedRedirect
	recordedResolvedModules       map[tspath.PathKey]module.ModeAwareCache[*module.ResolvedModule]
	recordedModuleResolutionsOnce sync.Once
	recordedModuleResolutions     map[recordedModuleResolutionKey]*module.ResolvedModule
	resolvedModulesInit           sync.Once
	resolvedModules               map[tspath.PathKey]*lazyResolvedModuleEntry
	syntacticDiagnosticsByPath    map[tspath.PathKey][]*ast.Diagnostic
}

type parsedResult struct {
	file                 *ast.SourceFile
	metadata             ast.SourceFileMetaData
	resolvedModules      module.ModeAwareCache[*module.ResolvedModule]
	syntacticDiagnostics []*ast.Diagnostic
	err                  error
}

// NewFromRoots parses, binds (unless opts.SkipBinding is set), and (unless
// opts.LazyModuleResolution is set) resolves direct imports for one immutable
// source universe (or one streamed batch within opts.Universe). The returned
// Program owns its source-file slice and AST generation; callers must build a
// new Program after source changes.
func NewFromRoots(opts RootOptions) (*Program, error) {
	if opts.Universe != nil && opts.SharedResolver != nil {
		return nil, errors.New("program: root construction cannot combine Universe and SharedResolver")
	}
	if opts.Universe != nil && opts.SkipBinding {
		return nil, errors.New("program: root construction cannot combine Universe and SkipBinding")
	}
	if opts.Universe != nil {
		if opts.Universe.resolver == nil || opts.Universe.cache == nil ||
			isNilInterface(opts.Universe.fs) || isNilInterface(opts.Universe.callerHost) ||
			isNilInterface(opts.Universe.snapshotHost) || opts.Universe.options == nil {
			return nil, errors.New("program: root universe must be created with NewRootUniverse")
		}
		if isNilInterface(opts.Host) ||
			sameInterfaceValue(opts.Host, opts.Universe.callerHost) ||
			sameInterfaceValue(opts.Host, opts.Universe.snapshotHost) {
			opts.Host = opts.Universe.snapshotHost
		} else {
			return nil, errors.New("program: batch compiler host does not match root universe")
		}
		if opts.CompilerOptions == nil {
			opts.CompilerOptions = opts.Universe.options
		}
		if opts.CurrentDirectory == "" {
			opts.CurrentDirectory = opts.Universe.currentDirectory.AsString()
		}
	}
	if isNilInterface(opts.Host) {
		return nil, errors.New("program: root construction requires a compiler host")
	}
	if opts.CompilerOptions == nil {
		return nil, errors.New("program: root construction requires compiler options")
	}
	fs := opts.Host.FS()
	if isNilInterface(fs) {
		return nil, errors.New("program: root construction requires a filesystem")
	}
	currentDirectory := resolveRootCurrentDirectory(opts.CurrentDirectory, opts.Host, opts.RootFileNames)
	rootFileNames, err := normalizeRootFileNames(opts.RootFileNames, currentDirectory, fs)
	if err != nil {
		return nil, err
	}

	var resolver programresolver.ProgramModuleResolver
	var sharedResolver bool
	var universeCache *derivedCache
	var resolvedOptions *core.CompilerOptions
	if opts.Universe != nil {
		if currentDirectory != opts.Universe.currentDirectory {
			return nil, fmt.Errorf(
				"program: batch current directory %q does not match root universe %q",
				currentDirectory,
				opts.Universe.currentDirectory,
			)
		}
		if !opts.CompilerOptions.Equals(opts.Universe.options) {
			return nil, errors.New("program: batch compiler options do not match root universe")
		}
		if fs.CaseSensitivity() != opts.Universe.fs.CaseSensitivity() {
			return nil, errors.New("program: batch filesystem case sensitivity does not match root universe")
		}
		cs := fs.CaseSensitivity()
		for _, absolute := range rootFileNames {
			pathKey := cs.PathKey(absolute.AsPath())
			universePath, ok := opts.Universe.fileByPath[pathKey]
			if !ok {
				return nil, fmt.Errorf("program: root %q is not a member of the root universe", absolute)
			}
			if universePath != absolute {
				return nil, fmt.Errorf(
					"program: root %q conflicts with root universe member %q for path %q",
					absolute,
					universePath,
					pathKey,
				)
			}
		}
		resolver = opts.Universe.resolver
		sharedResolver = true
		universeCache = opts.Universe.cache
		resolvedOptions = opts.Universe.options
	} else if opts.SharedResolver != nil {
		if opts.SharedResolver.resolver == nil || isNilInterface(opts.SharedResolver.fs) || opts.SharedResolver.options == nil {
			return nil, errors.New("program: shared resolver must be created with NewSharedResolver")
		}
		if !sameInterfaceValue(fs, opts.SharedResolver.fs) {
			return nil, errors.New("program: batch filesystem does not match shared resolver")
		}
		if currentDirectory != opts.SharedResolver.currentDirectory {
			return nil, fmt.Errorf(
				"program: batch current directory %q does not match shared resolver %q",
				currentDirectory,
				opts.SharedResolver.currentDirectory,
			)
		}
		if !opts.CompilerOptions.Equals(opts.SharedResolver.options) {
			return nil, errors.New("program: batch compiler options do not match shared resolver")
		}
		resolver = opts.SharedResolver.resolver
		sharedResolver = true
		resolvedOptions = opts.SharedResolver.options
	} else {
		resolvedOptions = CloneCompilerOptions(opts.CompilerOptions)
		resolver = newProgramResolver(module.ResolverOptions{
			Host:            &parsedResolutionHost{fs: fs, currentDirectory: currentDirectory},
			CompilerOptions: resolvedOptions,
		})
	}

	lazyModuleResolution := opts.LazyModuleResolution
	skipBinding := opts.SkipBinding
	backend := &parsedBackend{
		host:                 opts.Host,
		fs:                   fs,
		currentDirectory:     currentDirectory,
		options:              resolvedOptions,
		resolver:             resolver,
		sharedResolver:       sharedResolver,
		lazyModuleResolution: lazyModuleResolution,
		universe:             opts.Universe,
		knownRootPaths:       opts.KnownRootPaths,
		metadataByPath:       make(map[tspath.PathKey]ast.SourceFileMetaData, len(rootFileNames)),
		sourcesByPath:        make(map[tspath.PathKey]*ast.SourceFile, len(rootFileNames)),
	}
	if !lazyModuleResolution {
		backend.recordedResolvedModules = make(map[tspath.PathKey]module.ModeAwareCache[*module.ResolvedModule], len(rootFileNames))
	}
	results := make([]parsedResult, len(rootFileNames))

	parse := func(index int) {
		rootFileName := rootFileNames[index]
		file, metadata := backend.parse(rootFileName)
		if file == nil {
			results[index].err = fmt.Errorf("program: could not read root %q", rootFileName)
			return
		}
		syntacticDiagnostics := backend.computeSyntacticDiagnostics(file)
		var resolvedModules module.ModeAwareCache[*module.ResolvedModule]
		if !lazyModuleResolution {
			resolvedModules = backend.resolveImports(file, metadata, nil, "")
		}
		if !skipBinding {
			binder.BindSourceFile(file)
		}
		results[index] = parsedResult{
			file:                 file,
			metadata:             metadata,
			resolvedModules:      resolvedModules,
			syntacticDiagnostics: syntacticDiagnostics,
		}
	}

	workerCount := min(runtime.GOMAXPROCS(0), len(results))
	if opts.SingleThreaded || workerCount < 2 {
		for index := range results {
			parse(index)
		}
	} else {
		var next atomic.Int64
		work := core.NewWorkGroup(0)
		for range workerCount {
			work.Queue(func() {
				for {
					index := int(next.Add(1) - 1)
					if index >= len(results) {
						return
					}
					parse(index)
				}
			})
		}
		work.RunAndWait()
	}

	backend.files = make([]*ast.SourceFile, 0, len(results))
	for _, result := range results {
		if result.err != nil {
			return nil, result.err
		}
		if previous := backend.sourcesByPath[result.file.PathKey()]; previous != nil {
			if previous != result.file {
				return nil, fmt.Errorf(
					"program: source universe contains different ASTs for path %q",
					result.file.PathKey(),
				)
			}
			continue
		}
		backend.install(result.file, result.metadata, result.resolvedModules, result.syntacticDiagnostics)
		backend.files = append(backend.files, result.file)
	}
	return &Program{source: backend, cache: &derivedCache{}, universeCache: universeCache}, nil
}

func normalizeRootFileNames(rootFileNames []string, currentDirectory tspath.RootedDirectoryPath, fs vfs.FS) ([]tspath.RootedFilePath, error) {
	normalized := make([]tspath.RootedFilePath, 0, len(rootFileNames))
	seen := make(map[tspath.PathKey]tspath.RootedFilePath, len(rootFileNames))
	caseSensitivity := fs.CaseSensitivity()
	for _, rootFileName := range rootFileNames {
		absolute := tspath.ToRootedFilePath(rootFileName, currentDirectory)
		path := caseSensitivity.PathKey(absolute.AsPath())
		if previous, duplicate := seen[path]; duplicate {
			if previous != absolute {
				return nil, fmt.Errorf(
					"program: roots %q and %q have the same path identity %q",
					previous,
					absolute,
					path,
				)
			}
			continue
		}
		seen[path] = absolute
		normalized = append(normalized, absolute)
	}
	return normalized, nil
}

func isNilInterface(value any) bool {
	if value == nil {
		return true
	}
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return reflected.IsNil()
	default:
		return false
	}
}

func isComparableInterfaceValue(value any) bool {
	if value == nil {
		return false
	}
	return reflect.ValueOf(value).Comparable()
}

func sameInterfaceValue(left, right any) bool {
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

// CloneCompilerOptions returns a deep copy of options suitable for caching or
// mutating independently of the caller's slice/map/pointer fields.
func CloneCompilerOptions(options *core.CompilerOptions) *core.CompilerOptions {
	if options == nil {
		return nil
	}
	cloned := options.Clone()
	cloned.CustomConditions = slices.Clone(options.CustomConditions)
	cloned.Lib = slices.Clone(options.Lib)
	cloned.ModuleSuffixes = slices.Clone(options.ModuleSuffixes)
	cloned.Plugins = slices.Clone(options.Plugins)
	cloned.RootDirs = slices.Clone(options.RootDirs)
	cloned.TypeRoots = slices.Clone(options.TypeRoots)
	cloned.Types = slices.Clone(options.Types)
	if options.Paths != nil {
		paths := options.Paths.Clone()
		for k, v := range options.Paths.Entries() {
			paths.Set(k, slices.Clone(v))
		}
		cloned.Paths = paths
	}
	if options.MaxNodeModuleJsDepth != nil {
		depth := *options.MaxNodeModuleJsDepth
		cloned.MaxNodeModuleJsDepth = &depth
	}
	if options.Checkers != nil {
		checkers := *options.Checkers
		cloned.Checkers = &checkers
	}
	return cloned
}

// NewFromBoundSources creates a source-only rslint Program from an already-
// bound subset of one ts-go Program. The ts-go Program supplies
// non-type source services and ownership validation, but is deliberately not
// exposed through the returned facade: files never gain type-aware rule
// eligibility merely because construction reused source services from ts-go.
func NewFromBoundSources(
	typeScript *compiler.Program,
	files []*ast.SourceFile,
) (*Program, error) {
	if typeScript == nil {
		return nil, errors.New("program: bound-source construction requires source services")
	}
	options := typeScript.Options()
	if options == nil {
		return nil, errors.New("program: bound-source construction requires compiler options")
	}
	host := typeScript.Host()
	if isNilInterface(host) {
		return nil, errors.New("program: bound-source construction requires a compiler host")
	}
	fs := host.FS()
	if isNilInterface(fs) {
		return nil, errors.New("program: bound-source construction requires a filesystem")
	}
	currentDirectory := typeScript.GetCurrentDirectory()

	contentMappers := buildContentMapperResolution(typeScript, nil)
	projectRefDts := buildProjectReferenceDtsData(typeScript)
	pkgCache := packagejson.NewInfoCache(fs.CaseSensitivity())
	hasPkgEntries := false
	typeScript.PackageJsonCacheEntries(func(_ tspath.PathKey, entry *packagejson.InfoCacheEntry) bool {
		if entry != nil {
			pkgCache.Set(entry.PackageDirectory, entry)
			hasPkgEntries = true
		}
		return true
	})
	if hasPkgEntries {
		pkgCache = pkgCache.Clone()
	}
	backend := &parsedBackend{
		host:                    host,
		fs:                      fs,
		projectRefDts:           projectRefDts,
		currentDirectory:        currentDirectory,
		options:                 options,
		contentMappers:          contentMappers,
		metadataByPath:          make(map[tspath.PathKey]ast.SourceFileMetaData, len(files)),
		sourcesByPath:           make(map[tspath.PathKey]*ast.SourceFile, len(files)),
		recordedResolvedModules: make(map[tspath.PathKey]module.ModeAwareCache[*module.ResolvedModule], len(files)),
	}
	backend.resolver = newProgramResolver(module.ResolverOptions{
		Host:             &parsedResolutionHost{fs: backend.resolutionFS(), currentDirectory: currentDirectory},
		CompilerOptions:  options,
		ContentMappers:   contentMappers,
		PackageJsonCache: pkgCache,
	})
	normalized, err := normalizeSourceFiles(files)
	if err != nil {
		return nil, err
	}
	compilerResolvedModules := typeScript.GetResolvedModules()
	var (
		compilerIndexBuilt bool
		compilerIndex      map[recordedModuleResolutionKey]*module.ResolvedModule
	)
	getCompilerIndex := func() map[recordedModuleResolutionKey]*module.ResolvedModule {
		if !compilerIndexBuilt {
			compilerIndexBuilt = true
			compilerIndex = buildCompilerModuleResolutionIndex(typeScript, compilerResolvedModules, currentDirectory)
		}
		return compilerIndex
	}
	for _, file := range normalized {
		if !file.IsBound() {
			return nil, fmt.Errorf("program: source %q is not bound", file.FileName())
		}
		if typeScript.GetSourceFile(file.FileName()) != file {
			return nil, fmt.Errorf("program: source services do not own source %q", file.FileName())
		}
		if typeScript.IsSourceFileDefaultLibrary(file.PathKey()) {
			if backend.defaultLibPaths == nil {
				backend.defaultLibPaths = make(map[tspath.PathKey]struct{})
			}
			backend.defaultLibPaths[file.PathKey()] = struct{}{}
		}
		var redirect module.ResolvedProjectReference
		if r := typeScript.GetRedirectForResolution(file); r != nil {
			redirect = r
		}
		sourcePath := typeScript.GetSourceOfProjectReferenceIfOutputIncluded(file).AsString()
		if redirect != nil || (sourcePath != "" && sourcePath != file.FileName().AsString()) {
			if backend.redirectsByPath == nil {
				backend.redirectsByPath = make(map[tspath.PathKey]parsedRedirect)
			}
			backend.redirectsByPath[file.PathKey()] = parsedRedirect{
				redirect:   redirect,
				sourcePath: sourcePath,
			}
		}
		metadata := typeScript.GetSourceFileMetaData(file.PathKey())
		resolvedModules := compilerResolvedModules[file.PathKey()]
		if resolvedModules == nil && fileHasResolvableImports(file) {
			resolvedModules = backend.resolveImports(file, metadata, redirect, sourcePath)
		} else if resolvedModules != nil {
			resolvedModules = backend.completeCompilerResolvedModules(
				file,
				metadata,
				resolvedModules,
				redirect,
				sourcePath,
				getCompilerIndex,
			)
		}
		backend.install(
			file,
			metadata,
			resolvedModules,
			backend.computeSyntacticDiagnostics(file),
		)
	}
	backend.files = normalized
	return &Program{source: backend, cache: &derivedCache{}}, nil
}

func normalizeSourceFiles(files []*ast.SourceFile) ([]*ast.SourceFile, error) {
	normalized := make([]*ast.SourceFile, 0, len(files))
	seenPaths := make(map[tspath.PathKey]*ast.SourceFile, len(files))
	for _, file := range files {
		if file == nil {
			continue
		}
		path := file.PathKey()
		if path == "" {
			return nil, fmt.Errorf("program: source %q has no Path", file.FileName())
		}
		if previous, duplicate := seenPaths[path]; duplicate {
			if previous != file {
				return nil, fmt.Errorf("program: source universe contains different ASTs for path %q", path)
			}
			continue
		}
		seenPaths[path] = file
		normalized = append(normalized, file)
	}
	return normalized, nil
}

func (p *parsedBackend) sourceFileMetaData(fileName tspath.RootedFilePath) ast.SourceFileMetaData {
	return sourceFileMetaDataFor(p.resolver, p.options, fileName)
}

func sourceFileMetaDataFor(resolver programresolver.ProgramModuleResolver, options *core.CompilerOptions, fileName tspath.RootedFilePath) ast.SourceFileMetaData {
	packageJSONScope := resolver.GetPackageScopeForPath(fileName.Directory())
	moduleResolutionKind := options.GetModuleResolutionKind()

	var packageJSONType string
	var packageJSONDirectory tspath.RootedDirectoryPath
	if packageJSONScope.Exists() {
		packageJSONDirectory = packageJSONScope.PackageDirectory.AsDirectoryPath()
		if value, ok := packageJSONScope.Contents.Type.GetValue(); ok {
			hasExplicitFormat := fileName.ExtensionIsOneOf([]string{
				tspath.ExtensionMts,
				tspath.ExtensionCts,
				tspath.ExtensionMjs,
				tspath.ExtensionCjs,
			})
			usesNodeFormat := core.ModuleResolutionKindNode16 <= moduleResolutionKind &&
				moduleResolutionKind <= core.ModuleResolutionKindNodeNext
			if (!hasExplicitFormat && usesNodeFormat) || fileName.ContainsLowercaseDirectorySequence("/node_modules/") {
				packageJSONType = value
			}
		}
	}

	return ast.SourceFileMetaData{
		PackageJsonType:      packageJSONType,
		PackageJsonDirectory: packageJSONDirectory,
		ImpliedNodeFormat:    ast.GetImpliedNodeFormatForFile(fileName, packageJSONType),
	}
}

func (p *parsedBackend) parse(fileName tspath.RootedFilePath) (*ast.SourceFile, ast.SourceFileMetaData) {
	metadata := p.sourceFileMetaData(fileName)
	file := p.host.GetSourceFile(ast.SourceFileParseOptions{
		FileName:                       fileName,
		PathKey:                        p.fs.CaseSensitivity().PathKey(fileName.AsPath()),
		ExternalModuleIndicatorOptions: ast.GetExternalModuleIndicatorOptions(fileName, p.options, metadata),
	})
	return file, metadata
}

func fileHasResolvableImports(file *ast.SourceFile) bool {
	if file == nil {
		return false
	}
	if len(file.Imports()) > 0 {
		return true
	}
	for _, augmentation := range file.ModuleAugmentations {
		if augmentation.Kind == ast.KindStringLiteral {
			return true
		}
	}
	return false
}

func (p *parsedBackend) ensureResolvedModulesTable() {
	p.resolvedModulesInit.Do(func() {
		count := 0
		for _, file := range p.files {
			if fileHasResolvableImports(file) {
				count++
			}
		}
		if count == 0 {
			return
		}
		entries := make([]lazyResolvedModuleEntry, count)
		table := make(map[tspath.PathKey]*lazyResolvedModuleEntry, count)
		idx := 0
		for _, file := range p.files {
			if fileHasResolvableImports(file) {
				table[file.PathKey()] = &entries[idx]
				idx++
			}
		}
		p.resolvedModules = table
	})
}

func (p *parsedBackend) resolvedModulesForFile(file *ast.SourceFile) module.ModeAwareCache[*module.ResolvedModule] {
	if file == nil {
		return nil
	}
	if recorded, ok := p.recordedResolvedModules[file.PathKey()]; ok {
		return recorded
	}
	if !p.lazyModuleResolution || !fileHasResolvableImports(file) {
		return nil
	}
	p.ensureResolvedModulesTable()
	entry := p.resolvedModules[file.PathKey()]
	if entry == nil {
		return nil
	}
	entry.once.Do(func() {
		pathKey := file.PathKey()
		metadata := p.metadataByPath[pathKey]
		var redirect module.ResolvedProjectReference
		var sourcePath string
		if r, ok := p.redirectsByPath[pathKey]; ok {
			redirect = r.redirect
			sourcePath = r.sourcePath
		}
		entry.modules = p.resolveImports(file, metadata, redirect, sourcePath)
	})
	return entry.modules
}

func (p *parsedBackend) containingFileFor(file *ast.SourceFile, sourcePath string) tspath.RootedFilePath {
	if sourcePath != "" {
		if rooted, ok := tryToRootedFilePath(sourcePath, p.currentDirectory); ok {
			return rooted
		}
	}
	return file.FileName()
}

func isAmbientCompilerPlaceholder(file *ast.SourceFile, moduleName string, resolved *module.ResolvedModule) bool {
	return len(file.AmbientModuleNames) > 0 &&
		(resolved == nil || !resolved.IsResolved()) &&
		slices.Contains(file.AmbientModuleNames, moduleName)
}

// buildCompilerModuleResolutionIndex indexes actual (non-placeholder) module
// resolutions recorded by typeScript by (containingDirectory, moduleName,
// resolutionMode, redirectConfigName) so placeholders and source-phase gaps
// reuse matching compiler-generation results regardless of file order.
func buildCompilerModuleResolutionIndex(
	typeScript *compiler.Program,
	compilerResolvedModules map[tspath.PathKey]module.ModeAwareCache[*module.ResolvedModule],
	currentDirectory tspath.RootedDirectoryPath,
) map[recordedModuleResolutionKey]*module.ResolvedModule {
	if len(compilerResolvedModules) == 0 {
		return nil
	}
	var index map[recordedModuleResolutionKey]*module.ResolvedModule
	for _, sf := range typeScript.SourceFiles() {
		modules := compilerResolvedModules[sf.PathKey()]
		if len(modules) == 0 {
			continue
		}
		var redirect module.ResolvedProjectReference
		if r := typeScript.GetRedirectForResolution(sf); r != nil {
			redirect = r
		}
		containingFile := sf.FileName()
		if sourcePath := typeScript.GetSourceOfProjectReferenceIfOutputIncluded(sf).AsString(); sourcePath != "" {
			if rooted, ok := tryToRootedFilePath(sourcePath, currentDirectory); ok {
				containingFile = rooted
			}
		}
		dir := containingFile.Directory()
		redirectName := redirectConfigName(redirect)
		for key, resolved := range modules {
			if resolved == nil || isAmbientCompilerPlaceholder(sf, key.Name, resolved) {
				continue
			}
			if index == nil {
				index = make(map[recordedModuleResolutionKey]*module.ResolvedModule)
			}
			cacheKey := recordedModuleResolutionKey{
				containingDirectory: dir,
				moduleName:          key.Name,
				resolutionMode:      key.Mode,
				redirectConfigName:  redirectName,
			}
			if _, exists := index[cacheKey]; !exists {
				index[cacheKey] = resolved
			}
		}
	}
	return index
}

// completeCompilerResolvedModules fills two gaps left in TypeScript's per-file
// resolvedModules map during compiler program construction:
//  1. Locally declared ambient module placeholders (`declare module '...'`),
//     which TypeScript records as empty results without consulting the resolver.
//  2. Source-phase imports (`import source ...` / `import.source(...)`), which
//     TypeScript skips when populating per-file resolvedModules.
//
// Any matching actual compiler lookup from the same directory, module name,
// resolution mode, and project-reference redirect is reused first so results
// stay consistent with the compiler generation regardless of file order. Only
// entries absent from the compiler index fall back to p.resolver, storing a
// non-nil empty *module.ResolvedModule when unresolved so later writes cannot
// alter queries on the published Program. The compiler's map is cloned
// copy-on-write only when a gap is found.
func (p *parsedBackend) completeCompilerResolvedModules(
	file *ast.SourceFile,
	metadata ast.SourceFileMetaData,
	resolvedModules module.ModeAwareCache[*module.ResolvedModule],
	redirect module.ResolvedProjectReference,
	sourcePath string,
	getCompilerIndex func() map[recordedModuleResolutionKey]*module.ResolvedModule,
) module.ModeAwareCache[*module.ResolvedModule] {
	var (
		cloned         module.ModeAwareCache[*module.ResolvedModule]
		containingFile tspath.RootedFilePath
		dir            tspath.RootedDirectoryPath
		redirectName   tspath.RootedFilePath
		compilerIndex  map[recordedModuleResolutionKey]*module.ResolvedModule
		initialized    bool
	)
	resolveGap := func(key module.ModeAwareCacheKey) *module.ResolvedModule {
		if !initialized {
			containingFile = p.containingFileFor(file, sourcePath)
			dir = containingFile.Directory()
			redirectName = redirectConfigName(redirect)
			if getCompilerIndex != nil {
				compilerIndex = getCompilerIndex()
			}
			initialized = true
		}
		if compilerIndex != nil {
			if existing, ok := compilerIndex[recordedModuleResolutionKey{
				containingDirectory: dir,
				moduleName:          key.Name,
				resolutionMode:      key.Mode,
				redirectConfigName:  redirectName,
			}]; ok {
				return existing
			}
		}
		resolved, _, _ := p.resolver.ResolveModuleName(key.Name, containingFile, key.Mode, redirect)
		if resolved == nil {
			resolved = &module.ResolvedModule{}
		}
		return resolved
	}

	if len(file.AmbientModuleNames) > 0 {
		for key, existing := range resolvedModules {
			if !isAmbientCompilerPlaceholder(file, key.Name, existing) {
				continue
			}
			if cloned == nil {
				cloned = maps.Clone(resolvedModules)
			}
			cloned[key] = resolveGap(key)
		}
	}

	if imports := file.Imports(); len(imports) > 0 {
		var optionsForFile *core.CompilerOptions
		for _, imp := range imports {
			if !ast.IsSourcePhaseImport(imp.Parent) {
				continue
			}
			name := imp.Text()
			if name == "" {
				continue
			}
			if optionsForFile == nil {
				optionsForFile = module.GetCompilerOptionsWithRedirect(p.options, redirect)
			}
			mode := compiler.GetModeForUsageLocation(file.FileName(), metadata, imp, optionsForFile)
			key := module.ModeAwareCacheKey{Name: name, Mode: mode}
			current := resolvedModules
			if cloned != nil {
				current = cloned
			}
			if existing, exists := current[key]; exists && existing != nil {
				continue
			}
			if cloned == nil {
				cloned = maps.Clone(resolvedModules)
			}
			cloned[key] = resolveGap(key)
		}
	}

	if cloned != nil {
		return cloned
	}
	return resolvedModules
}

// ensureRecordedModuleResolutions indexes per-file recorded resolutions by
// (containingDirectory, moduleName, resolutionMode, redirectConfigName)
// matching module.DefaultResolver's moduleResolutionCacheKey so
// ResolveModuleName and ResolveModuleNameAt stay consistent with
// GetResolvedModule across later filesystem writes without re-probing disk.
func (p *parsedBackend) ensureRecordedModuleResolutions() map[recordedModuleResolutionKey]*module.ResolvedModule {
	if len(p.recordedResolvedModules) == 0 {
		return nil
	}
	p.recordedModuleResolutionsOnce.Do(func() {
		total := 0
		for _, modules := range p.recordedResolvedModules {
			total += len(modules)
		}
		if total == 0 {
			return
		}
		table := make(map[recordedModuleResolutionKey]*module.ResolvedModule, total)
		for _, file := range p.files {
			modules := p.recordedResolvedModules[file.PathKey()]
			if len(modules) == 0 {
				continue
			}
			containingFile := file.FileName()
			var redirect module.ResolvedProjectReference
			if r, ok := p.redirectsByPath[file.PathKey()]; ok {
				redirect = r.redirect
				if r.sourcePath != "" {
					if rooted, ok := tryToRootedFilePath(r.sourcePath, p.currentDirectory); ok {
						containingFile = rooted
					}
				}
			}
			dir := containingFile.Directory()
			redirectName := redirectConfigName(redirect)
			for key, resolved := range modules {
				if resolved == nil {
					continue
				}
				cacheKey := recordedModuleResolutionKey{
					containingDirectory: dir,
					moduleName:          key.Name,
					resolutionMode:      key.Mode,
					redirectConfigName:  redirectName,
				}
				if _, exists := table[cacheKey]; !exists {
					table[cacheKey] = resolved
				}
			}
		}
		p.recordedModuleResolutions = table
	})
	return p.recordedModuleResolutions
}

func (p *parsedBackend) resolveImports(
	file *ast.SourceFile,
	metadata ast.SourceFileMetaData,
	redirect module.ResolvedProjectReference,
	sourcePath string,
) module.ModeAwareCache[*module.ResolvedModule] {
	imports := file.Imports()
	augmentations := file.ModuleAugmentations
	count := len(imports)
	for _, augmentation := range augmentations {
		if augmentation.Kind == ast.KindStringLiteral {
			count++
		}
	}
	if count == 0 {
		return nil
	}

	options := module.GetCompilerOptionsWithRedirect(p.options, redirect)
	containingFile := file.FileName()
	if sourcePath != "" {
		if rooted, ok := tryToRootedFilePath(sourcePath, p.currentDirectory); ok {
			containingFile = rooted
		}
	}
	resolutions := make(module.ModeAwareCache[*module.ResolvedModule], count)
	resolveOne := func(moduleName *ast.Node) {
		name := moduleName.Text()
		if name == "" {
			return
		}
		cacheName := name
		if p.sharedResolver {
			// Detach from file.Text() before caching inside a shared resolver
			// (RootUniverse or SharedResolver) so moduleResolutionCache keys
			// never pin a completed batch's source buffer across GC.
			cacheName = strings.Clone(name)
		}
		mode := compiler.GetModeForUsageLocation(file.FileName(), metadata, moduleName, options)
		resolved, _, _ := p.resolver.ResolveModuleName(cacheName, containingFile, mode, redirect)
		if resolved == nil {
			resolved = &module.ResolvedModule{}
		}
		resolutions[module.ModeAwareCacheKey{Name: name, Mode: mode}] = resolved
	}
	for _, moduleName := range imports {
		resolveOne(moduleName)
	}
	for _, augmentation := range augmentations {
		if augmentation.Kind == ast.KindStringLiteral {
			resolveOne(augmentation)
		}
	}
	return resolutions
}

func (p *parsedBackend) install(
	file *ast.SourceFile,
	metadata ast.SourceFileMetaData,
	resolvedModules module.ModeAwareCache[*module.ResolvedModule],
	syntacticDiagnostics []*ast.Diagnostic,
) {
	p.metadataByPath[file.PathKey()] = metadata
	p.sourcesByPath[file.PathKey()] = file
	if resolvedModules != nil {
		p.recordedResolvedModules[file.PathKey()] = resolvedModules
	}
	if len(syntacticDiagnostics) > 0 {
		if p.syntacticDiagnosticsByPath == nil {
			p.syntacticDiagnosticsByPath = make(map[tspath.PathKey][]*ast.Diagnostic)
		}
		p.syntacticDiagnosticsByPath[file.PathKey()] = syntacticDiagnostics
	}
}

func (p *parsedBackend) computeSyntacticDiagnostics(file *ast.SourceFile) []*ast.Diagnostic {
	return computeSyntacticDiagnosticsFor(file, p.options)
}

func computeSyntacticDiagnosticsFor(file *ast.SourceFile, options *core.CompilerOptions) []*ast.Diagnostic {
	diagnostics := append([]*ast.Diagnostic(nil), file.Diagnostics()...)
	diagnostics = append(diagnostics, file.JSDiagnostics()...)
	if ast.IsSourceFileJS(file) && !ast.IsCheckJSEnabledForFile(file, options) {
		diagnostics = append(diagnostics, compiler.GetAdditionalJSSyntacticDiagnostics(file, options)...)
	}
	return compiler.SortAndDeduplicateDiagnostics(diagnostics)
}

func hasSyntacticDiagnosticsFor(file *ast.SourceFile, options *core.CompilerOptions) bool {
	if len(file.Diagnostics()) != 0 || len(file.JSDiagnostics()) != 0 {
		return true
	}
	if ast.IsSourceFileJS(file) && !ast.IsCheckJSEnabledForFile(file, options) {
		return len(compiler.GetAdditionalJSSyntacticDiagnostics(file, options)) != 0
	}
	return false
}

func (p *parsedBackend) sourceFile(fileName string) *ast.SourceFile {
	rooted, ok := tryToRootedPath(fileName, p.currentDirectory)
	if !ok {
		return nil
	}
	return p.sourcesByPath[p.fs.CaseSensitivity().PathKey(rooted)]
}
