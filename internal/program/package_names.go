package program

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/diagnostics"
	"github.com/microsoft/TypeScript/tsc/shim/locale"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/packagejson"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

func packageNamesFromResolutions(
	getSourceFile func(string) *ast.SourceFile,
	moduleResolutions map[tspath.Path]module.ModeAwareCache[*module.ResolvedModule],
	typeResolutions map[tspath.Path]module.ModeAwareCache[*module.ResolvedTypeReferenceDirective],
	resolveModulePackageID func(tspath.Path, module.ModeAwareCacheKey, *module.ResolvedModule) module.PackageId,
	resolveTypePackageID func(tspath.Path, module.ModeAwareCacheKey, *module.ResolvedTypeReferenceDirective) module.PackageId,
) map[tspath.Path][]string {
	names := make(map[tspath.Path][]string)
	add := func(fileName string, packageID module.PackageId) {
		if packageID.Name == "" {
			return
		}
		file := getSourceFile(fileName)
		if file == nil {
			return
		}
		name := packageID.PackageName()
		if !slices.Contains(names[file.Path()], name) {
			names[file.Path()] = append(names[file.Path()], name)
		}
	}
	for containingPath, resolutions := range moduleResolutions {
		for key, resolution := range resolutions {
			if resolution != nil {
				pkgID := resolution.PackageId
				if resolveModulePackageID != nil {
					pkgID = resolveModulePackageID(containingPath, key, resolution)
				}
				add(resolution.ResolvedFileName, pkgID)
			}
		}
	}
	for containingPath, resolutions := range typeResolutions {
		for key, resolution := range resolutions {
			if resolution != nil {
				pkgID := resolution.PackageId
				if resolveTypePackageID != nil {
					pkgID = resolveTypePackageID(containingPath, key, resolution)
				}
				add(resolution.ResolvedFileName, pkgID)
			}
		}
	}
	return names
}

type pkgNameVersion struct {
	name    string
	version string
}

type pkgDirByteKey struct {
	name    string
	version string
	byteLen int
}

// packageDirUTF16Index answers exact O(1) queries over a compiler.Program's
// cached package.json entries without copying the cache or allocating for
// pure-ASCII programs:
//
//  1. hasNonASCIIPackageDirectory(name, version): whether any cached manifest
//     with that exact (name, version) lives in a non-ASCII directory.
//  2. lookupStartCodeUnits(name, version, byteLen): returns the unique UTF-16
//     sub-module start offset for cached manifests matching (name, version,
//     len(PackageDirectory)), avoiding trace re-resolution unless distinct
//     manifests collide on (name, version, byteLen) with different UTF-16
//     lengths.
type packageDirUTF16Index struct {
	raw               *compiler.Program
	nonASCIIScanned   bool
	nonASCIIByNameVer map[pkgNameVersion]struct{}
	resliceLookups    int
	byKeyBuilt        bool
	startCodeUnits    map[pkgDirByteKey]int
}

func newPackageDirUTF16Index(raw *compiler.Program) *packageDirUTF16Index {
	return &packageDirUTF16Index{raw: raw}
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func utf16SubModuleStart(pkgDir string) int {
	n := int(core.UTF16Len(pkgDir))
	if !strings.HasSuffix(pkgDir, "/") {
		n++
	}
	return n
}

func (idx *packageDirUTF16Index) hasNonASCIIPackageDirectory(name, version string) bool {
	if !idx.nonASCIIScanned {
		idx.nonASCIIScanned = true
		idx.raw.PackageJsonCacheEntries(func(key tspath.Path, entry *packagejson.InfoCacheEntry) bool {
			if entry == nil || !entry.Exists() {
				return true
			}
			if isASCII(entry.PackageDirectory) && isASCII(string(key)) {
				return true
			}
			pkgName, okName := entry.Contents.Name.GetValue()
			pkgVer, okVer := entry.Contents.Version.GetValue()
			if !okName || !okVer || pkgName == "" {
				return true
			}
			if idx.nonASCIIByNameVer == nil {
				idx.nonASCIIByNameVer = make(map[pkgNameVersion]struct{})
			}
			idx.nonASCIIByNameVer[pkgNameVersion{name: pkgName, version: pkgVer}] = struct{}{}
			return true
		})
	}
	if len(idx.nonASCIIByNameVer) == 0 {
		return false
	}
	_, ok := idx.nonASCIIByNameVer[pkgNameVersion{name: name, version: version}]
	return ok
}

func recordStartCodeUnits(m map[pkgDirByteKey]int, name, version, pkgDir string) {
	if pkgDir == "" {
		return
	}
	key := pkgDirByteKey{name: name, version: version, byteLen: len(pkgDir)}
	start := utf16SubModuleStart(pkgDir)
	if prev, exists := m[key]; !exists {
		m[key] = start
	} else if prev != start {
		m[key] = -1
	}
}

func (idx *packageDirUTF16Index) lookupStartCodeUnits(name, version string, byteLen int) (int, bool) {
	if name == "" || byteLen < 0 {
		return -1, false
	}
	// First lookup scans without allocating a full map (zero map overhead when
	// an ASCII project has only one Unicode package). Subsequent lookups build
	// the O(1) index so Unicode project roots stay O(1) per import.
	if !idx.byKeyBuilt {
		idx.resliceLookups++
		if idx.resliceLookups == 1 {
			found := false
			start := -1
			idx.raw.PackageJsonCacheEntries(func(key tspath.Path, entry *packagejson.InfoCacheEntry) bool {
				if entry == nil || !entry.Exists() {
					return true
				}
				pkgName, okName := entry.Contents.Name.GetValue()
				if !okName || pkgName != name {
					return true
				}
				pkgVer, okVer := entry.Contents.Version.GetValue()
				if !okVer || pkgVer != version {
					return true
				}
				checkDir := func(dir string) bool {
					if len(dir) != byteLen {
						return true
					}
					u := utf16SubModuleStart(dir)
					if !found {
						found = true
						start = u
					} else if start != u {
						start = -1
						return false
					}
					return true
				}
				if !checkDir(entry.PackageDirectory) {
					return false
				}
				keyDir := tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(string(key)))
				if keyDir != entry.PackageDirectory && !checkDir(keyDir) {
					return false
				}
				return true
			})
			return start, found && start >= 0
		}
		idx.byKeyBuilt = true
		idx.startCodeUnits = make(map[pkgDirByteKey]int)
		idx.raw.PackageJsonCacheEntries(func(key tspath.Path, entry *packagejson.InfoCacheEntry) bool {
			if entry == nil || !entry.Exists() {
				return true
			}
			pkgName, okName := entry.Contents.Name.GetValue()
			pkgVer, okVer := entry.Contents.Version.GetValue()
			if !okName || !okVer || pkgName == "" {
				return true
			}
			recordStartCodeUnits(idx.startCodeUnits, pkgName, pkgVer, entry.PackageDirectory)
			keyDir := tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(string(key)))
			if keyDir != entry.PackageDirectory {
				recordStartCodeUnits(idx.startCodeUnits, pkgName, pkgVer, keyDir)
			}
			return true
		})
	}
	start, ok := idx.startCodeUnits[pkgDirByteKey{name: name, version: version, byteLen: byteLen}]
	return start, ok && start >= 0
}

type traceRecoveryKey struct {
	containingDir  string
	fromInferred   bool
	name           string
	mode           core.ResolutionMode
	redirectConfig string
}

type singleTypeRootKey struct {
	opts     *core.CompilerOptions
	typeRoot string
}

type recoveredPackageID struct {
	id        module.PackageId
	nameUTF16 []uint16
}

var errReadOnlySnapshotFS = errors.New("program snapshot fs is read-only")

var (
	implicitTypeLibraryPrefix = []byte("   Entry point for implicit type library '")
	fromFileMarker            = []byte(" from file '")
)

type explainAutoTypeWriter struct {
	leadingSpaceFiles map[string]bool
	libRelNames       map[string]bool
	libPreemptedAuto  map[string]bool
	lineToNames       map[string][]string
	effectiveReason   int
	seen              map[string]bool
	firstDiscovery    []string
	libPreemptedFirst []string
	secondary         []string
}

func isLibOriginatedReason(trimmed []byte, libRelNames map[string]bool) bool {
	if bytes.HasPrefix(trimmed, []byte("   Library '")) || bytes.HasPrefix(trimmed, []byte("   Default library")) {
		return true
	}
	if len(libRelNames) == 0 {
		return false
	}
	idx := bytes.Index(trimmed, fromFileMarker)
	if idx < 0 {
		return false
	}
	rest := trimmed[idx+len(fromFileMarker):]
	end := bytes.IndexByte(rest, '\'')
	if end < 0 {
		return false
	}
	return libRelNames[string(rest[:end])]
}

func (w *explainAutoTypeWriter) Write(p []byte) (int, error) {
	trimmed := bytes.TrimSuffix(p, []byte("\n"))
	if !bytes.HasPrefix(trimmed, []byte("   ")) ||
		(len(w.leadingSpaceFiles) > 0 && w.leadingSpaceFiles[string(trimmed)]) {
		w.effectiveReason = 0
		return len(p), nil
	}
	if len(w.libRelNames) > 0 && isLibOriginatedReason(trimmed, w.libRelNames) {
		return len(p), nil
	}
	if bytes.HasPrefix(trimmed, implicitTypeLibraryPrefix) {
		if names := w.lineToNames[string(trimmed)]; len(names) > 0 {
			for _, name := range names {
				if w.seen[name] {
					continue
				}
				w.seen[name] = true
				if w.effectiveReason == 0 {
					if w.libPreemptedAuto[name] {
						w.libPreemptedFirst = append(w.libPreemptedFirst, name)
					} else {
						w.firstDiscovery = append(w.firstDiscovery, name)
					}
				} else {
					w.secondary = append(w.secondary, name)
				}
			}
		}
	}
	w.effectiveReason++
	return len(p), nil
}

func collectLibReachableFiles(raw *compiler.Program) map[tspath.Path]bool {
	var queue []*ast.SourceFile
	for _, sf := range raw.SourceFiles() {
		if !raw.IsSourceFileDefaultLibrary(sf.Path()) {
			// tsgo places all libFiles ahead of regular source files.
			break
		}
		if len(sf.ReferencedFiles) > 0 || len(sf.TypeReferenceDirectives) > 0 || len(sf.Imports()) > 0 {
			queue = append(queue, sf)
		}
	}
	if len(queue) == 0 {
		return nil
	}
	currDir := raw.Host().GetCurrentDirectory()
	caseSensitive := raw.Host().FS().UseCaseSensitiveFileNames()
	toPath := func(fileName string) tspath.Path {
		return tspath.ToPath(fileName, currDir, caseSensitive)
	}
	visited := make(map[tspath.Path]bool, len(queue)*2)
	enqueue := func(sf *ast.SourceFile) {
		if sf == nil || visited[sf.Path()] {
			return
		}
		visited[sf.Path()] = true
		queue = append(queue, sf)
	}
	for _, sf := range queue {
		visited[sf.Path()] = true
	}
	for len(queue) > 0 {
		sf := queue[0]
		queue = queue[1:]
		for _, ref := range sf.ReferencedFiles {
			enqueue(raw.GetSourceFileFromReference(sf, ref))
		}
		for _, ref := range sf.TypeReferenceDirectives {
			if res := raw.GetResolvedTypeReferenceDirectiveFromTypeReferenceDirective(ref, sf); res != nil && res.IsResolved() {
				enqueue(raw.GetSourceFileByPath(toPath(res.ResolvedFileName)))
			}
		}
		for _, imp := range sf.Imports() {
			if res := raw.GetResolvedModuleFromModuleSpecifier(sf, imp); res != nil && res.IsResolved() {
				enqueue(raw.GetSourceFileByPath(toPath(res.ResolvedFileName)))
			}
		}
	}
	return visited
}

type wildcardOrderKey struct {
	bucket   int
	index    int
	name     string
	hasOrder bool
}

func wildcardKeyForAutoName(
	name string,
	res *module.ResolvedTypeReferenceDirective,
	opts *core.CompilerOptions,
	typeRootPrefixes []string,
	currDir string,
	caseSensitive bool,
) wildcardOrderKey {
	starIdx := slices.Index(opts.Types, "*")
	explicitIdx := slices.Index(opts.Types, name)
	if explicitIdx >= 0 && explicitIdx < starIdx {
		return wildcardOrderKey{bucket: 0, index: explicitIdx, name: name, hasOrder: true}
	}
	if res != nil {
		target := res.ResolvedFileName
		if res.OriginalPath != "" {
			target = res.OriginalPath
		}
		targetPath := string(tspath.ToPath(tspath.NormalizePath(target), currDir, caseSensitive))
		for i, prefix := range typeRootPrefixes {
			if strings.HasPrefix(targetPath, prefix) {
				return wildcardOrderKey{bucket: 1, index: i, name: name, hasOrder: true}
			}
		}
	}
	if explicitIdx > starIdx {
		return wildcardOrderKey{bucket: 2, index: explicitIdx, name: name, hasOrder: true}
	}
	return wildcardOrderKey{bucket: 3, name: name}
}

func compareWildcardOrderKey(a, b wildcardOrderKey) int {
	if a.bucket != b.bucket {
		return a.bucket - b.bucket
	}
	if a.index != b.index {
		return a.index - b.index
	}
	return ecmascript.CompareStrings(a.name, b.name)
}

func initWildcardTypeNames(raw *compiler.Program, cache *derivedCache) {
	if raw == nil || cache == nil {
		return
	}
	opts := raw.Options()
	if opts == nil || !opts.UsesWildcardTypes() {
		return
	}
	cache.wildcardTypeNamesOnce.Do(func() {
		cache.wildcardTypeNames = wildcardAutoTypeDirectiveNames(raw)
	})
}

// wildcardAutoTypeDirectiveNames extracts the exact resolved automatic type
// directive order recorded inside raw's frozen file-include graph via
// ExplainFiles, without touching the live filesystem. Because tsgo records
// include reasons in collectFiles pre-order and appends each newly discovered
// source file before moving to the next automatic type directive, every file
// whose first non-lib include reason is an implicit type library entry point
// appears in ExplainFiles in the exact discovery order used when raw was built
// (including direct compiler.NewProgram and Program.UpdateProgram builds).
func wildcardAutoTypeDirectiveNames(raw *compiler.Program) []string {
	opts := raw.Options()
	if opts == nil || !opts.UsesWildcardTypes() || raw.Host() == nil || raw.Host().FS() == nil {
		return nil
	}
	currDir := raw.Host().GetCurrentDirectory()
	caseSensitive := raw.Host().FS().UseCaseSensitiveFileNames()
	autoContainingDir := currDir
	if opts.ConfigFilePath != "" {
		autoContainingDir = tspath.GetDirectoryPath(opts.ConfigFilePath)
	}
	autoPath := tspath.ToPath(tspath.CombinePaths(autoContainingDir, module.InferredTypesContainingFile), currDir, caseSensitive)
	autoRes := raw.GetResolvedTypeReferenceDirectives()[autoPath]
	if len(autoRes) == 0 {
		return nil
	}
	compareOpts := tspath.ComparePathsOptions{
		UseCaseSensitiveFileNames: caseSensitive,
		CurrentDirectory:          currDir,
	}
	libReachable := collectLibReachableFiles(raw)
	var libRelNames map[string]bool
	var libPreemptedAuto map[string]bool
	if len(libReachable) > 0 {
		libRelNames = make(map[string]bool, len(libReachable))
		for p := range libReachable {
			if sf := raw.GetSourceFileByPath(p); sf != nil {
				libRelNames[tspath.GetRelativePathFromDirectory(currDir, sf.FileName(), compareOpts)] = true
			}
		}
	}
	lineToNames := make(map[string][]string, len(autoRes))
	resolvedCount := 0
	for key, res := range autoRes {
		if key.Mode != core.ResolutionModeNone || res == nil || !res.IsResolved() {
			continue
		}
		resolvedCount++
		if len(libReachable) > 0 {
			resPath := tspath.ToPath(res.ResolvedFileName, currDir, caseSensitive)
			if libReachable[resPath] {
				if libPreemptedAuto == nil {
					libPreemptedAuto = make(map[string]bool)
				}
				libPreemptedAuto[key.Name] = true
			}
		}
		var line string
		if res.PackageId.Name != "" {
			line = "   Entry point for implicit type library '" + key.Name + "' with packageId '" + res.PackageId.String() + "'"
		} else {
			line = "   Entry point for implicit type library '" + key.Name + "'"
		}
		lineToNames[line] = append(lineToNames[line], key.Name)
	}
	if resolvedCount == 0 {
		return nil
	}
	for _, names := range lineToNames {
		if len(names) > 1 {
			slices.SortFunc(names, ecmascript.CompareStrings)
		}
	}
	var leadingSpaceFiles map[string]bool
	for _, sf := range raw.SourceFiles() {
		if strings.Contains(sf.FileName(), "/   ") {
			rel := tspath.GetRelativePathFromDirectory(currDir, sf.FileName(), compareOpts)
			if strings.HasPrefix(rel, "   ") {
				if leadingSpaceFiles == nil {
					leadingSpaceFiles = make(map[string]bool)
				}
				leadingSpaceFiles[rel] = true
			}
		}
	}
	writer := explainAutoTypeWriter{
		leadingSpaceFiles: leadingSpaceFiles,
		libRelNames:       libRelNames,
		libPreemptedAuto:  libPreemptedAuto,
		lineToNames:       lineToNames,
		seen:              make(map[string]bool, resolvedCount),
		firstDiscovery:    make([]string, 0, resolvedCount),
	}
	raw.ExplainFiles(&writer, locale.Default)
	result := make([]string, 0, resolvedCount)
	if len(writer.libPreemptedFirst) == 0 {
		result = append(result, writer.firstDiscovery...)
	} else {
		typeRoots, _ := opts.GetEffectiveTypeRoots(currDir)
		typeRootPrefixes := make([]string, len(typeRoots))
		for i, root := range typeRoots {
			rp := string(tspath.ToPath(tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(root)), currDir, caseSensitive))
			if !strings.HasSuffix(rp, "/") {
				rp += "/"
			}
			typeRootPrefixes[i] = rp
		}
		keyFor := func(name string) wildcardOrderKey {
			return wildcardKeyForAutoName(
				name,
				autoRes[module.ModeAwareCacheKey{Name: name, Mode: core.ResolutionModeNone}],
				opts,
				typeRootPrefixes,
				currDir,
				caseSensitive,
			)
		}
		slices.SortFunc(writer.libPreemptedFirst, func(a, b string) int {
			return compareWildcardOrderKey(keyFor(a), keyFor(b))
		})
		i, j := 0, 0
		for i < len(writer.firstDiscovery) && j < len(writer.libPreemptedFirst) {
			kA := keyFor(writer.firstDiscovery[i])
			kB := keyFor(writer.libPreemptedFirst[j])
			if kA.hasOrder && compareWildcardOrderKey(kB, kA) < 0 {
				result = append(result, writer.libPreemptedFirst[j])
				j++
			} else {
				result = append(result, writer.firstDiscovery[i])
				i++
			}
		}
		result = append(result, writer.firstDiscovery[i:]...)
		result = append(result, writer.libPreemptedFirst[j:]...)
	}
	result = append(result, writer.secondary...)
	if len(result) < resolvedCount {
		missing := make([]string, 0, resolvedCount-len(result))
		for key, res := range autoRes {
			if key.Mode == core.ResolutionModeNone && res != nil && res.IsResolved() && !writer.seen[key.Name] {
				missing = append(missing, key.Name)
			}
		}
		slices.SortFunc(missing, ecmascript.CompareStrings)
		result = append(result, missing...)
	}
	return result
}

// programSnapshotFS implements vfs.FS purely from a compiler.Program's frozen
// in-memory state (loaded source files, symlink original paths, and cached
// package.json entries) so PackageId recovery never reads live disk state.
type programSnapshotFS struct {
	raw            *compiler.Program
	currDir        string
	caseSensitive  bool
	frozenPkgCache *packagejson.InfoCache
	extraFiles     map[tspath.Path]bool
	knownDirs      map[tspath.Path]bool
	realPaths      map[tspath.Path]string
}

func newProgramSnapshotFS(
	raw *compiler.Program,
) (*programSnapshotFS, *packagejson.InfoCache) {
	currDir := raw.Host().GetCurrentDirectory()
	caseSensitive := raw.Host().FS().UseCaseSensitiveFileNames()
	fileHint := len(raw.SourceFiles())
	fs := &programSnapshotFS{
		raw:           raw,
		currDir:       currDir,
		caseSensitive: caseSensitive,
		knownDirs:     make(map[tspath.Path]bool, fileHint),
	}
	fs.addDirPath(fs.toPath(currDir))
	for _, sf := range raw.SourceFiles() {
		fs.addDirPath(tspath.Path(tspath.GetDirectoryPath(string(sf.Path()))))
	}
	for _, fileMods := range raw.GetResolvedModules() {
		for _, res := range fileMods {
			if res == nil || res.OriginalPath == "" || !res.IsResolved() {
				continue
			}
			fs.addSymlinkFile(res.OriginalPath, res.ResolvedFileName)
		}
	}
	for _, fileTypes := range raw.GetResolvedTypeReferenceDirectives() {
		for _, res := range fileTypes {
			if res == nil || res.OriginalPath == "" || !res.IsResolved() {
				continue
			}
			fs.addSymlinkFile(res.OriginalPath, res.ResolvedFileName)
		}
	}
	frozenPkgCache := packagejson.NewInfoCache(currDir, caseSensitive)
	raw.PackageJsonCacheEntries(func(key tspath.Path, entry *packagejson.InfoCacheEntry) bool {
		if entry == nil {
			return true
		}
		frozenPkgCache.Set(string(key), entry)
		if entry.DirectoryExists || entry.Exists() {
			fs.addDirPath(tspath.Path(tspath.GetDirectoryPath(string(key))))
		}
		return true
	})
	fs.frozenPkgCache = frozenPkgCache
	return fs, frozenPkgCache
}

func (s *programSnapshotFS) toPath(fileName string) tspath.Path {
	return tspath.ToPath(fileName, s.currDir, s.caseSensitive)
}

func (s *programSnapshotFS) addSymlinkFile(originalPath string, resolvedFileName string) {
	norm := tspath.NormalizePath(originalPath)
	p := s.toPath(norm)
	if s.extraFiles == nil {
		s.extraFiles = make(map[tspath.Path]bool)
		s.realPaths = make(map[tspath.Path]string)
	}
	if !s.extraFiles[p] {
		s.extraFiles[p] = true
		s.addDirPath(tspath.Path(tspath.GetDirectoryPath(string(p))))
	}
	s.realPaths[p] = resolvedFileName
}

func (s *programSnapshotFS) addDirPath(dir tspath.Path) {
	cur := tspath.Path(tspath.RemoveTrailingDirectorySeparator(string(dir)))
	for cur != "" {
		if s.knownDirs[cur] {
			return
		}
		s.knownDirs[cur] = true
		parent := tspath.Path(tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(string(cur))))
		if parent == cur {
			return
		}
		cur = parent
	}
}

func (s *programSnapshotFS) UseCaseSensitiveFileNames() bool { return s.caseSensitive }
func (s *programSnapshotFS) FileExists(path string) bool {
	p := s.toPath(path)
	if s.raw.GetSourceFileByPath(p) != nil || s.extraFiles[p] {
		return true
	}
	if strings.HasSuffix(string(p), "/package.json") {
		if entry := s.frozenPkgCache.Get(string(p)); entry != nil && entry.Exists() {
			return true
		}
	}
	return false
}
func (s *programSnapshotFS) ReadFile(string) (string, bool)  { return "", false }
func (s *programSnapshotFS) WriteFile(string, string) error  { return errReadOnlySnapshotFS }
func (s *programSnapshotFS) AppendFile(string, string) error { return errReadOnlySnapshotFS }
func (s *programSnapshotFS) Remove(string) error             { return errReadOnlySnapshotFS }
func (s *programSnapshotFS) Chtimes(string, time.Time, time.Time) error {
	return errReadOnlySnapshotFS
}
func (s *programSnapshotFS) DirectoryExists(path string) bool {
	return s.knownDirs[s.toPath(tspath.RemoveTrailingDirectorySeparator(path))]
}
func (s *programSnapshotFS) GetAccessibleEntries(string) vfs.Entries { return vfs.Entries{} }
func (s *programSnapshotFS) Stat(string) vfs.FileInfo                { return nil }
func (s *programSnapshotFS) WalkDir(string, vfs.WalkDirFunc) error   { return nil }
func (s *programSnapshotFS) Realpath(path string) string {
	if len(s.realPaths) == 0 {
		return path
	}
	if rp, ok := s.realPaths[s.toPath(path)]; ok {
		return rp
	}
	return path
}

type programSnapshotHost struct {
	fs      vfs.FS
	currDir string
}

func (h *programSnapshotHost) FS() vfs.FS                  { return h.fs }
func (h *programSnapshotHost) GetCurrentDirectory() string { return h.currDir }

// packageIDRecoverer recovers PackageId values omitted by tsgo's
// loadNodeModuleFromDirectory (resolveTypeReferenceDirective,
// resolveFromTypeRoot, and nodeLoadModuleByRelativeName) and corrects UTF-16
// subpath slicing against a lazily constructed frozen in-memory snapshot.
type packageIDRecoverer struct {
	raw                     *compiler.Program
	compareOpts             tspath.ComparePathsOptions
	pkgDirIndex             *packageDirUTF16Index
	frozenPkgCache          *packagejson.InfoCache
	snapshotHost            module.ResolutionHost
	traceResolvers          map[*core.CompilerOptions]*module.Resolver
	noTypeRootsResolvers    map[*core.CompilerOptions]*module.Resolver
	singleTypeRootResolvers map[singleTypeRootKey]*module.Resolver
	parsedPaths             map[*core.CompilerOptions]*module.ParsedPatterns
	moduleCache             map[traceRecoveryKey]recoveredPackageID
	typeRefCache            map[traceRecoveryKey]recoveredPackageID
}

func newPackageIDRecoverer(raw *compiler.Program, compareOpts tspath.ComparePathsOptions) *packageIDRecoverer {
	return &packageIDRecoverer{
		raw:         raw,
		compareOpts: compareOpts,
		pkgDirIndex: newPackageDirUTF16Index(raw),
	}
}

func (r *packageIDRecoverer) ensureSnapshot() {
	if r.snapshotHost != nil {
		return
	}
	snapshotFS, frozenPkgCache := newProgramSnapshotFS(r.raw)
	r.frozenPkgCache = frozenPkgCache
	r.snapshotHost = &programSnapshotHost{
		fs:      snapshotFS,
		currDir: r.compareOpts.CurrentDirectory,
	}
}

func (r *packageIDRecoverer) toPath(fileName string) tspath.Path {
	return tspath.ToPath(fileName, r.compareOpts.CurrentDirectory, r.compareOpts.UseCaseSensitiveFileNames)
}

func (r *packageIDRecoverer) newFrozenResolver(opts *core.CompilerOptions) *module.Resolver {
	return module.NewResolverWithOptions(r.snapshotHost, opts, "", "", module.ResolverOptions{
		PackageJsonCache: r.frozenPkgCache,
	})
}

func (r *packageIDRecoverer) getTraceResolver(optionsForFile *core.CompilerOptions) *module.Resolver {
	r.ensureSnapshot()
	if r.traceResolvers == nil {
		r.traceResolvers = make(map[*core.CompilerOptions]*module.Resolver)
	}
	if cached, ok := r.traceResolvers[optionsForFile]; ok {
		return cached
	}
	var opts *core.CompilerOptions
	if optionsForFile != nil {
		opts = optionsForFile.Clone()
	} else {
		opts = &core.CompilerOptions{}
	}
	opts.TraceResolution = core.TSTrue
	resolver := r.newFrozenResolver(opts)
	r.traceResolvers[optionsForFile] = resolver
	return resolver
}

func (r *packageIDRecoverer) getNoTypeRootsTraceResolver(optionsForFile *core.CompilerOptions) *module.Resolver {
	r.ensureSnapshot()
	if r.noTypeRootsResolvers == nil {
		r.noTypeRootsResolvers = make(map[*core.CompilerOptions]*module.Resolver)
	}
	if cached, ok := r.noTypeRootsResolvers[optionsForFile]; ok {
		return cached
	}
	var opts *core.CompilerOptions
	if optionsForFile != nil {
		opts = optionsForFile.Clone()
	} else {
		opts = &core.CompilerOptions{}
	}
	opts.TraceResolution = core.TSTrue
	opts.TypeRoots = nil
	resolver := r.newFrozenResolver(opts)
	r.noTypeRootsResolvers[optionsForFile] = resolver
	return resolver
}

func (r *packageIDRecoverer) getSingleTypeRootResolver(
	optionsForFile *core.CompilerOptions,
	typeRoot string,
) *module.Resolver {
	r.ensureSnapshot()
	if r.singleTypeRootResolvers == nil {
		r.singleTypeRootResolvers = make(map[singleTypeRootKey]*module.Resolver)
	}
	key := singleTypeRootKey{opts: optionsForFile, typeRoot: typeRoot}
	if cached, ok := r.singleTypeRootResolvers[key]; ok {
		return cached
	}
	var opts *core.CompilerOptions
	if optionsForFile != nil {
		opts = optionsForFile.Clone()
	} else {
		opts = &core.CompilerOptions{}
	}
	opts.TraceResolution = core.TSTrue
	opts.TypeRoots = []string{typeRoot}
	resolver := r.newFrozenResolver(opts)
	r.singleTypeRootResolvers[key] = resolver
	return resolver
}

func (r *packageIDRecoverer) getParsedPaths(opts *core.CompilerOptions) *module.ParsedPatterns {
	if opts == nil || opts.Paths.Size() == 0 {
		return nil
	}
	if r.parsedPaths == nil {
		r.parsedPaths = make(map[*core.CompilerOptions]*module.ParsedPatterns)
	}
	if cached, ok := r.parsedPaths[opts]; ok {
		return cached
	}
	parsed := module.TryParsePatterns(opts.Paths)
	r.parsedPaths[opts] = parsed
	return parsed
}

func (r *packageIDRecoverer) typesVersionsSubstCount(pkgJsonPath string, pattern string) int {
	entry := r.frozenPkgCache.Get(string(r.toPath(pkgJsonPath)))
	if entry == nil || !entry.Exists() {
		return 0
	}
	vp := entry.Contents.GetVersionPaths(nil)
	if !vp.Exists() {
		return 0
	}
	paths := vp.GetPaths()
	if paths == nil {
		return 0
	}
	return len(paths.GetOrZero(pattern))
}

// resolveFromSingleTypeRoot runs tsgo's primary typeRoot lookup for exactly one
// configured typeRoot (with fromInferredTypesContainingFile=true so secondary
// node_modules lookup is skipped). Testing each configured typeRoot in
// isolation prevents a failed typeRoot's manifest from ever bleeding into a
// later typeRoot's resolution trace.
func (r *packageIDRecoverer) resolveFromSingleTypeRoot(
	optionsForFile *core.CompilerOptions,
	containingDir string,
	name string,
	mode core.ResolutionMode,
	typeRoot string,
	wantResolvedFile string,
) (recoveredPackageID, bool) {
	resolver := r.getSingleTypeRootResolver(optionsForFile, typeRoot)
	inferredFile := tspath.CombinePaths(containingDir, module.InferredTypesContainingFile)
	tracedRes, trace := resolver.ResolveTypeReferenceDirective(name, inferredFile, mode, nil)
	if tracedRes == nil || !tracedRes.IsResolved() {
		return recoveredPackageID{}, false
	}
	if tspath.ComparePaths(tspath.NormalizePath(tracedRes.ResolvedFileName), tspath.NormalizePath(wantResolvedFile), r.compareOpts) != 0 {
		return recoveredPackageID{}, true
	}
	if tracedRes.PackageId.Name != "" {
		if resolved, ok := r.resolveExistingPackageID(tracedRes.ResolvedFileName, tracedRes.OriginalPath, tracedRes.PackageId); ok {
			return resolved, true
		}
		return r.reslicePackageIDFromTrace(trace, tracedRes.PackageId, tracedRes.ResolvedFileName, tracedRes.OriginalPath), true
	}
	if recovered := r.packageIDFromTrace(trace, false); recovered.id.Name != "" {
		return recovered, true
	}
	return recoveredPackageID{}, true
}

func (r *packageIDRecoverer) modulePackageID(
	optionsForFile *core.CompilerOptions,
	redirect module.ResolvedProjectReference,
	containingFile string,
	moduleName string,
	mode core.ResolutionMode,
	res *module.ResolvedModule,
) recoveredPackageID {
	if res == nil || !res.IsResolved() {
		return recoveredPackageID{}
	}
	containingDir := tspath.GetDirectoryPath(containingFile)
	resliceExisting := false
	if res.PackageId.Name != "" {
		if resolved, ok := r.resolveExistingPackageID(res.ResolvedFileName, res.OriginalPath, res.PackageId); ok {
			return resolved
		}
		if moduleName == "" || containingFile == "" {
			return recoveredPackageID{id: res.PackageId}
		}
		resliceExisting = true
	}
	if moduleName == "" || containingFile == "" {
		return recoveredPackageID{}
	}
	isRelative := tspath.IsExternalModuleNameRelative(moduleName)
	hasTypeRoots := optionsForFile != nil && optionsForFile.TypeRoots != nil
	if !resliceExisting {
		// Fast path: tsgo's loadNodeModuleFromDirectory is reachable for module
		// imports only via relative/rootDirs directory lookups, matching tsconfig
		// paths, or custom typeRoots.
		if isRelative {
			candidate := tspath.RemoveTrailingDirectorySeparator(tspath.GetNormalizedAbsolutePath(moduleName, containingDir))
			hasRootDirs := optionsForFile != nil && len(optionsForFile.RootDirs) > 0
			r.ensureSnapshot()
			entry := r.frozenPkgCache.Get(string(r.toPath(tspath.CombinePaths(candidate, "package.json"))))
			if !hasRootDirs && (entry == nil || !entry.Exists()) {
				return recoveredPackageID{}
			}
		} else {
			matchesPaths := false
			if parsed := r.getParsedPaths(optionsForFile); parsed != nil {
				matched := module.MatchPatternOrExact(parsed, moduleName)
				matchesPaths = matched.IsValid()
			}
			if !hasTypeRoots && !matchesPaths {
				return recoveredPackageID{}
			}
		}
	}

	var redirectConfig string
	if redirect != nil {
		redirectConfig = redirect.ConfigName()
	}
	key := traceRecoveryKey{
		containingDir:  containingDir,
		name:           moduleName,
		mode:           mode,
		redirectConfig: redirectConfig,
	}
	if r.moduleCache != nil {
		if cached, ok := r.moduleCache[key]; ok {
			return cached
		}
	}
	var recovered recoveredPackageID
	if resliceExisting {
		tracedRes, trace := r.getTraceResolver(optionsForFile).ResolveModuleName(moduleName, containingFile, mode, nil)
		if tracedRes != nil && tracedRes.IsResolved() &&
			tspath.ComparePaths(tspath.NormalizePath(tracedRes.ResolvedFileName), tspath.NormalizePath(res.ResolvedFileName), r.compareOpts) == 0 {
			recovered = r.reslicePackageIDFromTrace(trace, res.PackageId, res.ResolvedFileName, res.OriginalPath)
		} else {
			recovered = recoveredPackageID{id: res.PackageId}
		}
	} else if isRelative {
		tracedRes, trace := r.getTraceResolver(optionsForFile).ResolveModuleName(moduleName, containingFile, mode, nil)
		if tracedRes != nil && tracedRes.IsResolved() &&
			tspath.ComparePaths(tspath.NormalizePath(tracedRes.ResolvedFileName), tspath.NormalizePath(res.ResolvedFileName), r.compareOpts) == 0 {
			if tracedRes.PackageId.Name != "" {
				if resolved, ok := r.resolveExistingPackageID(tracedRes.ResolvedFileName, tracedRes.OriginalPath, tracedRes.PackageId); ok {
					recovered = resolved
				} else {
					recovered = r.reslicePackageIDFromTrace(trace, tracedRes.PackageId, tracedRes.ResolvedFileName, tracedRes.OriginalPath)
				}
			} else {
				recovered = r.packageIDFromTrace(trace, false)
			}
		}
	} else {
		// Resolve without TypeRoots first so paths/node_modules resolutions
		// stay isolated from resolveFromTypeRoot, then isolate each configured
		// typeRoot individually if resolveFromTypeRoot handled the import.
		tracedRes, trace := r.getNoTypeRootsTraceResolver(optionsForFile).ResolveModuleName(moduleName, containingFile, mode, nil)
		if tracedRes != nil && tracedRes.IsResolved() {
			if tspath.ComparePaths(tspath.NormalizePath(tracedRes.ResolvedFileName), tspath.NormalizePath(res.ResolvedFileName), r.compareOpts) == 0 {
				if tracedRes.PackageId.Name != "" {
					if resolved, ok := r.resolveExistingPackageID(tracedRes.ResolvedFileName, tracedRes.OriginalPath, tracedRes.PackageId); ok {
						recovered = resolved
					} else {
						recovered = r.reslicePackageIDFromTrace(trace, tracedRes.PackageId, tracedRes.ResolvedFileName, tracedRes.OriginalPath)
					}
				} else {
					recovered = r.packageIDFromTrace(trace, true)
				}
			}
		} else if hasTypeRoots && optionsForFile.NoDtsResolution != core.TSTrue {
			for _, typeRoot := range optionsForFile.TypeRoots {
				if pkgID, resolved := r.resolveFromSingleTypeRoot(optionsForFile, containingDir, moduleName, mode, typeRoot, res.ResolvedFileName); resolved {
					recovered = pkgID
					break
				}
			}
		}
	}
	if r.moduleCache == nil {
		r.moduleCache = make(map[traceRecoveryKey]recoveredPackageID)
	}
	r.moduleCache[key] = recovered
	return recovered
}

func (r *packageIDRecoverer) typeRefPackageID(
	optionsForFile *core.CompilerOptions,
	redirect module.ResolvedProjectReference,
	containingFile string,
	typeRefName string,
	mode core.ResolutionMode,
	res *module.ResolvedTypeReferenceDirective,
) recoveredPackageID {
	if res == nil || !res.IsResolved() {
		return recoveredPackageID{}
	}
	containingDir := tspath.GetDirectoryPath(containingFile)
	resliceExisting := false
	if res.PackageId.Name != "" {
		if resolved, ok := r.resolveExistingPackageID(res.ResolvedFileName, res.OriginalPath, res.PackageId); ok {
			return resolved
		}
		if typeRefName == "" || containingFile == "" {
			return recoveredPackageID{id: res.PackageId}
		}
		resliceExisting = true
	}
	if typeRefName == "" || containingFile == "" {
		return recoveredPackageID{}
	}
	if !resliceExisting && !res.Primary {
		if !tspath.IsExternalModuleNameRelative(typeRefName) {
			return recoveredPackageID{}
		}
		candidate := tspath.RemoveTrailingDirectorySeparator(tspath.GetNormalizedAbsolutePath(typeRefName, containingDir))
		r.ensureSnapshot()
		entry := r.frozenPkgCache.Get(string(r.toPath(tspath.CombinePaths(candidate, "package.json"))))
		if entry == nil || !entry.Exists() {
			return recoveredPackageID{}
		}
	}

	var redirectConfig string
	if redirect != nil {
		redirectConfig = redirect.ConfigName()
	}
	key := traceRecoveryKey{
		containingDir:  containingDir,
		fromInferred:   strings.HasSuffix(containingFile, module.InferredTypesContainingFile),
		name:           typeRefName,
		mode:           mode,
		redirectConfig: redirectConfig,
	}
	if r.typeRefCache != nil {
		if cached, ok := r.typeRefCache[key]; ok {
			return cached
		}
	}
	var recovered recoveredPackageID
	if res.Primary && optionsForFile != nil && optionsForFile.TypeRoots != nil {
		for _, typeRoot := range optionsForFile.TypeRoots {
			if pkgID, resolved := r.resolveFromSingleTypeRoot(optionsForFile, containingDir, typeRefName, mode, typeRoot, res.ResolvedFileName); resolved {
				recovered = pkgID
				break
			}
		}
		if resliceExisting && recovered.id.Name == "" {
			recovered = recoveredPackageID{id: res.PackageId}
		}
	} else {
		tracedRes, trace := r.getTraceResolver(optionsForFile).ResolveTypeReferenceDirective(typeRefName, containingFile, mode, nil)
		if tracedRes != nil && tracedRes.IsResolved() &&
			tspath.ComparePaths(tspath.NormalizePath(tracedRes.ResolvedFileName), tspath.NormalizePath(res.ResolvedFileName), r.compareOpts) == 0 {
			if resliceExisting {
				recovered = r.reslicePackageIDFromTrace(trace, res.PackageId, res.ResolvedFileName, res.OriginalPath)
			} else if tracedRes.PackageId.Name != "" {
				if resolved, ok := r.resolveExistingPackageID(tracedRes.ResolvedFileName, tracedRes.OriginalPath, tracedRes.PackageId); ok {
					recovered = resolved
				} else {
					recovered = r.reslicePackageIDFromTrace(trace, tracedRes.PackageId, tracedRes.ResolvedFileName, tracedRes.OriginalPath)
				}
			} else {
				recovered = r.packageIDFromTrace(trace, false)
			}
		} else if resliceExisting {
			recovered = recoveredPackageID{id: res.PackageId}
		}
	}
	if r.typeRefCache == nil {
		r.typeRefCache = make(map[traceRecoveryKey]recoveredPackageID)
	}
	r.typeRefCache[key] = recovered
	return recovered
}

func tsgoByteSubModule(normWinning string, pkgDir string) string {
	if len(normWinning) > len(pkgDir) {
		return normWinning[len(pkgDir)+1:]
	}
	return ""
}

// reslicePackageIDFromTrace preserves tsgo's authoritative PackageId identity
// (Name, Version, PeerDependencies) and only re-slices SubModuleName using
// UTF-16 code units against the exact traced package directory that produced
// existing. Matching (Name, Version, tsgoByteSubModule) plus nested-before-
// parent priority ensures parent export-map probes and post-file manifest
// lookups never replace a nested or standalone package's identity.
func (r *packageIDRecoverer) reslicePackageIDFromTrace(
	trace []module.DiagAndArgs,
	existing module.PackageId,
	resolvedFileName string,
	originalPath string,
) recoveredPackageID {
	var candidates []string
	var parentExportProbe string
	var expectTypesVersionsPattern bool
	var typesVersionsRemaining int

	reset := func() {
		candidates = candidates[:0]
		parentExportProbe = ""
		expectTypesVersionsPattern = false
		typesVersionsRemaining = 0
	}

	prependCandidate := func(pkgJsonPath string) {
		candidates = append(candidates, "")
		copy(candidates[1:], candidates)
		candidates[0] = pkgJsonPath
	}

	promoteCandidate := func(pkgJsonPath string) {
		for i, c := range candidates {
			if c == pkgJsonPath {
				if i > 0 {
					copy(candidates[1:i+1], candidates[:i])
					candidates[0] = pkgJsonPath
				}
				return
			}
		}
	}

	var winningFile string
	for _, entry := range trace {
		switch entry.Message {
		case diagnostics.X_package_json_has_a_peerDependencies_field,
			diagnostics.Resolution_of_non_relative_name_failed_trying_with_modern_Node_resolution_features_disabled_to_see_if_npm_library_needs_configuration_update,
			diagnostics.Module_name_0_was_successfully_resolved_to_1_with_Package_ID_2,
			diagnostics.Module_name_0_was_successfully_resolved_to_1,
			diagnostics.Type_reference_directive_0_was_successfully_resolved_to_1_with_Package_ID_2_primary_Colon_3,
			diagnostics.Type_reference_directive_0_was_successfully_resolved_to_1_primary_Colon_2:
			goto done
		case diagnostics.File_0_exists_use_it_as_a_name_resolution_result:
			if winningFile == "" && len(entry.Args) >= 1 {
				if s, ok := entry.Args[0].(string); ok {
					winningFile = s
				}
			}
		case diagnostics.Found_package_json_at_0,
			diagnostics.File_0_exists_according_to_earlier_cached_lookups:
			if len(entry.Args) >= 1 {
				if pkgJsonPath, ok := entry.Args[0].(string); ok && strings.HasSuffix(pkgJsonPath, "/package.json") {
					if winningFile != "" {
						// Post-file getPackageJsonInfo (typeRoots/relative node_modules files).
						prependCandidate(pkgJsonPath)
					} else {
						pkgDir := tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(pkgJsonPath))
						if len(candidates) > 0 {
							prevDir := tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(candidates[0]))
							if prevDir != pkgDir && strings.HasPrefix(prevDir, pkgDir+"/") {
								// Nested package resolution probes the parent manifest solely to
								// inspect its exports map; keep nested package ahead until exports
								// actually takes over.
								candidates = append(candidates, "")
								copy(candidates[2:], candidates[1:])
								candidates[1] = pkgJsonPath
								parentExportProbe = pkgJsonPath
							} else {
								prependCandidate(pkgJsonPath)
								parentExportProbe = ""
							}
						} else {
							candidates = append(candidates, pkgJsonPath)
							parentExportProbe = ""
						}
						expectTypesVersionsPattern = false
						typesVersionsRemaining = 0
					}
				}
			}
		case diagnostics.Using_0_subpath_1_with_target_2,
			diagnostics.Entering_conditional_exports,
			diagnostics.Export_specifier_0_does_not_exist_in_package_json_scope_at_path_1:
			if winningFile == "" && parentExportProbe != "" {
				promoteCandidate(parentExportProbe)
				parentExportProbe = ""
			}
		case diagnostics.File_0_does_not_exist,
			diagnostics.File_0_does_not_exist_according_to_earlier_cached_lookups:
			if winningFile == "" && len(entry.Args) >= 1 {
				if p, ok := entry.Args[0].(string); ok && strings.HasSuffix(p, "/package.json") {
					missingDir := tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(p))
					if len(candidates) > 0 {
						prevDir := tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(candidates[0]))
						if prevDir != missingDir && strings.HasPrefix(prevDir, missingDir+"/") {
							continue
						}
					}
					reset()
				}
			}
		case diagnostics.X_package_json_has_a_typesVersions_entry_0_that_matches_compiler_version_1_looking_for_a_pattern_to_match_module_name_2:
			if winningFile == "" && len(candidates) > 0 {
				expectTypesVersionsPattern = true
				typesVersionsRemaining = 0
			}
		case diagnostics.Module_name_0_matched_pattern_1:
			if winningFile == "" && expectTypesVersionsPattern && len(candidates) > 0 {
				expectTypesVersionsPattern = false
				if len(entry.Args) >= 2 {
					if pattern, ok := entry.Args[1].(string); ok {
						typesVersionsRemaining = r.typesVersionsSubstCount(candidates[0], pattern)
						if typesVersionsRemaining == 0 && parentExportProbe != "" {
							if count := r.typesVersionsSubstCount(parentExportProbe, pattern); count > 0 {
								promoteCandidate(parentExportProbe)
								parentExportProbe = ""
								typesVersionsRemaining = count
							}
						}
					}
				}
			}
		case diagnostics.Trying_substitution_0_candidate_module_location_Colon_1:
			if winningFile == "" {
				if typesVersionsRemaining > 0 && len(candidates) > 0 {
					typesVersionsRemaining--
				} else {
					reset()
				}
			}
		case diagnostics.Loading_module_0_from_node_modules_folder_target_file_types_Colon_1,
			diagnostics.Resolving_module_0_from_1,
			diagnostics.Resolving_with_primary_search_path_0,
			diagnostics.Looking_up_in_node_modules_folder_initial_location_0,
			diagnostics.Loading_0_from_the_root_dir_1_candidate_location_2,
			diagnostics.Module_resolution_using_rootDirs_has_failed:
			if winningFile == "" {
				reset()
			}
		}
	}
done:

	if winningFile == "" {
		if originalPath != "" {
			winningFile = originalPath
		} else {
			winningFile = resolvedFileName
		}
	}
	normWinning := tspath.NormalizePath(winningFile)
	for _, pkgJsonPath := range candidates {
		entry := r.frozenPkgCache.Get(string(r.toPath(pkgJsonPath)))
		if entry == nil || !entry.Exists() {
			continue
		}
		name, okName := entry.Contents.Name.GetValue()
		version, okVer := entry.Contents.Version.GetValue()
		if !okName || !okVer || name != existing.Name || version != existing.Version {
			continue
		}
		pkgDir := tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(pkgJsonPath))
		if tsgoByteSubModule(normWinning, pkgDir) != existing.SubModuleName {
			continue
		}
		subModule, nameUTF16 := slicePackageSubModule(existing.Name, pkgDir, normWinning)
		resliced := existing
		resliced.SubModuleName = subModule
		return recoveredPackageID{
			id:        resliced,
			nameUTF16: nameUTF16,
		}
	}
	return recoveredPackageID{id: existing}
}

// packageIDFromTrace reads the resolution trace up to the first accepted file
// (`File_0_exists_use_it_as_a_name_resolution_result`). Used only when tsgo
// omitted PackageId altogether (loadNodeModuleFromDirectory in
// resolveTypeReferenceDirective, resolveFromTypeRoot, and
// nodeLoadModuleByRelativeName).
func (r *packageIDRecoverer) packageIDFromTrace(
	trace []module.DiagAndArgs,
	stopAtNodeModules bool,
) recoveredPackageID {
	var activePkgDir string
	var activePkgJsonPath string
	var expectTypesVersionsPattern bool
	var typesVersionsRemaining int

	reset := func() {
		activePkgDir = ""
		activePkgJsonPath = ""
		expectTypesVersionsPattern = false
		typesVersionsRemaining = 0
	}

	var winningFile string
	for _, entry := range trace {
		switch entry.Message {
		case diagnostics.File_0_exists_use_it_as_a_name_resolution_result:
			if len(entry.Args) >= 1 {
				if s, ok := entry.Args[0].(string); ok {
					winningFile = s
				}
			}
		case diagnostics.Found_package_json_at_0,
			diagnostics.File_0_exists_according_to_earlier_cached_lookups:
			if len(entry.Args) >= 1 {
				if pkgJsonPath, ok := entry.Args[0].(string); ok && strings.HasSuffix(pkgJsonPath, "/package.json") {
					activePkgJsonPath = pkgJsonPath
					activePkgDir = tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(pkgJsonPath))
					expectTypesVersionsPattern = false
					typesVersionsRemaining = 0
				}
			}
		case diagnostics.File_0_does_not_exist,
			diagnostics.File_0_does_not_exist_according_to_earlier_cached_lookups:
			if len(entry.Args) >= 1 {
				if p, ok := entry.Args[0].(string); ok && strings.HasSuffix(p, "/package.json") {
					missingDir := tspath.RemoveTrailingDirectorySeparator(tspath.GetDirectoryPath(p))
					if activePkgDir != "" && activePkgDir != missingDir && strings.HasPrefix(activePkgDir, missingDir+"/") {
						continue
					}
					reset()
				}
			}
		case diagnostics.X_package_json_has_a_typesVersions_entry_0_that_matches_compiler_version_1_looking_for_a_pattern_to_match_module_name_2:
			if activePkgDir != "" {
				expectTypesVersionsPattern = true
				typesVersionsRemaining = 0
			}
		case diagnostics.Module_name_0_matched_pattern_1:
			if expectTypesVersionsPattern {
				expectTypesVersionsPattern = false
				if len(entry.Args) >= 2 {
					if pattern, ok := entry.Args[1].(string); ok {
						typesVersionsRemaining = r.typesVersionsSubstCount(activePkgJsonPath, pattern)
					}
				}
			}
		case diagnostics.Trying_substitution_0_candidate_module_location_Colon_1:
			if typesVersionsRemaining > 0 && activePkgDir != "" {
				typesVersionsRemaining--
			} else {
				reset()
			}
		case diagnostics.Loading_module_0_from_node_modules_folder_target_file_types_Colon_1:
			if stopAtNodeModules {
				return recoveredPackageID{}
			}
			reset()
		case diagnostics.Resolving_module_0_from_1,
			diagnostics.Resolving_with_primary_search_path_0,
			diagnostics.Looking_up_in_node_modules_folder_initial_location_0,
			diagnostics.Loading_0_from_the_root_dir_1_candidate_location_2,
			diagnostics.Module_resolution_using_rootDirs_has_failed:
			reset()
		}
		if winningFile != "" {
			break
		}
	}

	if winningFile == "" || activePkgDir == "" {
		return recoveredPackageID{}
	}
	entry := r.frozenPkgCache.Get(string(r.toPath(activePkgJsonPath)))
	if entry == nil || !entry.Exists() {
		return recoveredPackageID{}
	}
	name, okName := entry.Contents.Name.GetValue()
	version, okVer := entry.Contents.Version.GetValue()
	if !okName || !okVer || name == "" {
		return recoveredPackageID{}
	}
	// Match TypeScript's withPackageId: `r.path.slice(pkgDir.length + 1)` using
	// UTF-16 code units on the pre-realpath winning file path.
	normWinning := tspath.NormalizePath(winningFile)
	subModule, nameUTF16 := slicePackageSubModule(name, activePkgDir, normWinning)
	return recoveredPackageID{
		id: module.PackageId{
			Name:          name,
			Version:       version,
			SubModuleName: subModule,
		},
		nameUTF16: nameUTF16,
	}
}

// resolveExistingPackageID resolves any tsgo PackageId whose exact UTF-16
// SubModuleName is known directly:
//  1. Pure ASCII winning path with no non-ASCII cached manifest for that
//     (name, version) — zero allocations, zero trace calls.
//  2. Non-empty SubModuleName whose (name, version, len(pkgDir)) maps to a
//     unique UTF-16 start offset in the program's cached manifests — O(1) exact
//     UTF-16 slicing without tracing or building a snapshot.
//
// Only ambiguous colliding manifests or empty byte-sliced sub-paths return
// false and fall back to reslicePackageIDFromTrace.
func (r *packageIDRecoverer) resolveExistingPackageID(
	resolvedFileName string,
	originalPath string,
	pkgID module.PackageId,
) (recoveredPackageID, bool) {
	target := resolvedFileName
	if originalPath != "" {
		target = originalPath
	}
	normTarget := tspath.NormalizePath(target)
	if utf8.ValidString(pkgID.SubModuleName) && isASCII(normTarget) &&
		!r.pkgDirIndex.hasNonASCIIPackageDirectory(pkgID.Name, pkgID.Version) {
		return recoveredPackageID{id: pkgID}, true
	}
	if pkgID.SubModuleName != "" {
		byteLen := len(normTarget) - len(pkgID.SubModuleName) - 1
		if startCodeUnits, ok := r.pkgDirIndex.lookupStartCodeUnits(pkgID.Name, pkgID.Version, byteLen); ok {
			if utf8.ValidString(pkgID.SubModuleName) &&
				int(core.UTF16Len(normTarget[:len(normTarget)-len(pkgID.SubModuleName)])) == startCodeUnits {
				return recoveredPackageID{id: pkgID}, true
			}
			subModule, nameUTF16 := slicePackageSubModuleAt(pkgID.Name, startCodeUnits, normTarget)
			resliced := pkgID
			resliced.SubModuleName = subModule
			return recoveredPackageID{
				id:        resliced,
				nameUTF16: nameUTF16,
			}, true
		}
	}
	return recoveredPackageID{}, false
}

func slicePackageSubModuleAt(pkgName string, startCodeUnits int, normWinning string) (string, []uint16) {
	if isASCII(normWinning) {
		if startCodeUnits >= len(normWinning) {
			return "", nil
		}
		return normWinning[startCodeUnits:], nil
	}
	codeUnits := ecmascript.StringCodeUnits(normWinning)
	if startCodeUnits >= len(codeUnits) {
		return "", nil
	}
	subUnits := codeUnits[startCodeUnits:]
	subModule := string(utf16.Decode(subUnits))
	// Taking a suffix of a valid UTF-8 string's UTF-16 encoding can only leave
	// an unpaired surrogate at index 0 (when slicing through a surrogate pair).
	if len(subUnits) > 0 && 0xDC00 <= subUnits[0] && subUnits[0] <= 0xDFFF {
		prefix := ecmascript.StringCodeUnits(pkgName)
		full := make([]uint16, 0, len(prefix)+1+len(subUnits))
		full = append(full, prefix...)
		full = append(full, '/')
		full = append(full, subUnits...)
		return subModule, full
	}
	return subModule, nil
}

func slicePackageSubModule(pkgName string, activePkgDir string, normWinning string) (string, []uint16) {
	if isASCII(activePkgDir) && isASCII(normWinning) {
		start := len(activePkgDir)
		if !strings.HasSuffix(activePkgDir, "/") {
			start++
		}
		if start >= len(normWinning) {
			return "", nil
		}
		return normWinning[start:], nil
	}
	return slicePackageSubModuleAt(pkgName, utf16SubModuleStart(activePkgDir), normWinning)
}

func (b *compilerBackend) resolutionContextForPath(path tspath.Path, defaultFile string) (*core.CompilerOptions, module.ResolvedProjectReference, string) {
	if sf := b.raw.GetSourceFileByPath(path); sf != nil {
		var redirect module.ResolvedProjectReference
		if r := b.raw.GetRedirectForResolution(sf); r != nil {
			redirect = r
		}
		containingFile := sf.FileName()
		if src := b.raw.GetSourceOfProjectReferenceIfOutputIncluded(sf); src != "" {
			containingFile = src
		}
		return module.GetCompilerOptionsWithRedirect(b.raw.Options(), redirect), redirect, containingFile
	}
	return b.raw.Options(), nil, defaultFile
}

func (b *compilerBackend) packageNamesBySourceFile(getSourceFile func(string) *ast.SourceFile) map[tspath.Path][]string {
	currDir := b.raw.Host().GetCurrentDirectory()
	compareOpts := tspath.ComparePathsOptions{
		UseCaseSensitiveFileNames: b.raw.Host().FS().UseCaseSensitiveFileNames(),
		CurrentDirectory:          currDir,
	}
	autoDir := currDir
	if opts := b.raw.Options(); opts != nil && opts.ConfigFilePath != "" {
		autoDir = tspath.GetDirectoryPath(opts.ConfigFilePath)
	}
	autoContainingFile := tspath.CombinePaths(autoDir, module.InferredTypesContainingFile)
	recoverer := newPackageIDRecoverer(b.raw, compareOpts)
	return packageNamesFromResolutions(
		getSourceFile,
		b.raw.GetResolvedModules(),
		b.raw.GetResolvedTypeReferenceDirectives(),
		func(containingPath tspath.Path, key module.ModeAwareCacheKey, res *module.ResolvedModule) module.PackageId {
			opts, redirect, file := b.resolutionContextForPath(containingPath, autoContainingFile)
			return recoverer.modulePackageID(opts, redirect, file, key.Name, key.Mode, res).id
		},
		func(containingPath tspath.Path, key module.ModeAwareCacheKey, res *module.ResolvedTypeReferenceDirective) module.PackageId {
			opts, redirect, file := b.resolutionContextForPath(containingPath, autoContainingFile)
			return recoverer.typeRefPackageID(opts, redirect, file, key.Name, key.Mode, res).id
		},
	)
}

func (b *compilerBackend) sourceFilePackageNames() []PackageNameEntry {
	raw := b.raw
	resolvedModules := raw.GetResolvedModules()
	typeResolutions := raw.GetResolvedTypeReferenceDirectives()
	if len(resolvedModules) == 0 && len(typeResolutions) == 0 {
		return nil
	}

	var maxDepth int
	if opts := raw.Options(); opts != nil && opts.MaxNodeModuleJsDepth != nil {
		maxDepth = *opts.MaxNodeModuleJsDepth
	}

	currDir := raw.Host().GetCurrentDirectory()
	caseSensitive := raw.Host().FS().UseCaseSensitiveFileNames()
	compareOpts := tspath.ComparePathsOptions{
		UseCaseSensitiveFileNames: caseSensitive,
		CurrentDirectory:          currDir,
	}
	toPath := func(fileName string) tspath.Path {
		return tspath.ToPath(fileName, currDir, caseSensitive)
	}
	autoDir := currDir
	if opts := raw.Options(); opts != nil && opts.ConfigFilePath != "" {
		autoDir = tspath.GetDirectoryPath(opts.ConfigFilePath)
	}
	autoContainingFile := tspath.CombinePaths(autoDir, module.InferredTypesContainingFile)
	defaultLibDir := tspath.GetNormalizedAbsolutePath(raw.Host().DefaultLibraryPath(), currDir)
	recoverer := newPackageIDRecoverer(raw, compareOpts)

	libSourceFile := func(libFileName string) *ast.SourceFile {
		if libFileName == "" {
			return nil
		}
		if opts := raw.Options(); opts != nil && opts.LibReplacement.IsTrue() && libFileName != "lib.d.ts" {
			resolveFrom := tspath.CombinePaths(autoDir, "__lib_node_modules_lookup_"+libFileName+"__.ts")
			if fileMods := resolvedModules[toPath(resolveFrom)]; len(fileMods) > 0 {
				for _, res := range fileMods {
					if res != nil && res.IsResolved() {
						if sf := raw.GetSourceFileByPath(toPath(res.ResolvedFileName)); sf != nil {
							return sf
						}
					}
				}
			}
		}
		return raw.GetSourceFileByPath(toPath(tspath.CombinePaths(defaultLibDir, libFileName)))
	}

	fileHint := len(raw.SourceFiles())
	entries := make([]PackageNameEntry, 0, fileHint)
	seenPaths := make(map[tspath.Path]bool, fileHint)
	lowestDepth := make(map[*ast.SourceFile]int, fileHint)

	var visitFile func(file *ast.SourceFile, depth int)
	recordAndVisit := func(fileName string, recovered recoveredPackageID, depth int) {
		if fileName == "" {
			return
		}
		path := toPath(fileName)
		// Only files actually admitted into the Program belong in
		// sourceFileToPackageName (excludes e.g. JS-only packages when allowJs
		// is false, elided imports, and unloaded files).
		target := raw.GetSourceFileByPath(path)
		if target == nil {
			return
		}
		if !seenPaths[path] {
			seenPaths[path] = true
			if recovered.id.Name != "" {
				entries = append(entries, PackageNameEntry{
					Path:      path,
					Name:      recovered.id.PackageName(),
					NameUTF16: recovered.nameUTF16,
				})
			}
		}
		// Redirected duplicate package installs share target's SourceFile with
		// target.Path() != path; neither TypeScript nor tsgo traverses subtasks
		// through a redirected duplicate.
		if target.Path() == path {
			visitFile(target, depth)
		}
	}
	visitModuleRes := func(
		file *ast.SourceFile,
		optionsForFile *core.CompilerOptions,
		redirect module.ResolvedProjectReference,
		containingFile string,
		moduleName string,
		mode core.ResolutionMode,
		res *module.ResolvedModule,
		depth int,
	) {
		if res == nil || !res.IsResolved() {
			return
		}
		resolvedFileName := res.ResolvedFileName
		isJsFile := !res.ResolvedUsingExtraExtensions &&
			!tspath.FileExtensionIsOneOf(resolvedFileName, tspath.SupportedTSExtensionsWithJsonFlat) &&
			raw.GetRedirectForResolution(ast.NewHasFileName(resolvedFileName, toPath(resolvedFileName))) == nil
		if isJsFile && (optionsForFile == nil || !optionsForFile.GetAllowJS()) {
			return
		}
		if optionsForFile != nil && module.GetResolutionDiagnostic(optionsForFile, res, file) != nil {
			return
		}
		nextDepth := depth
		if res.IsExternalLibraryImport {
			nextDepth++
		}
		isJsFileFromNodeModules := res.IsExternalLibraryImport && isJsFile && strings.Contains(resolvedFileName, "/node_modules/")
		if isJsFileFromNodeModules && nextDepth > maxDepth {
			return
		}
		pkgID := recoverer.modulePackageID(optionsForFile, redirect, containingFile, moduleName, mode, res)
		recordAndVisit(resolvedFileName, pkgID, nextDepth)
	}
	visitTypeRes := func(
		optionsForFile *core.CompilerOptions,
		redirect module.ResolvedProjectReference,
		containingFile string,
		typeRefName string,
		mode core.ResolutionMode,
		res *module.ResolvedTypeReferenceDirective,
		depth int,
	) {
		if res == nil || !res.IsResolved() {
			return
		}
		nextDepth := depth
		if res.IsExternalLibraryImport {
			nextDepth++
		}
		pkgID := recoverer.typeRefPackageID(optionsForFile, redirect, containingFile, typeRefName, mode, res)
		recordAndVisit(res.ResolvedFileName, pkgID, nextDepth)
	}
	visitImplicit := func(
		file *ast.SourceFile,
		optionsForFile *core.CompilerOptions,
		redirect module.ResolvedProjectReference,
		containingFile string,
		name string,
		depth int,
	) {
		if name == "" {
			return
		}
		fileMods := resolvedModules[file.Path()]
		if len(fileMods) == 0 {
			return
		}
		mode := raw.GetDefaultResolutionModeForFile(file)
		if res := fileMods[module.ModeAwareCacheKey{Name: name, Mode: mode}]; res != nil {
			visitModuleRes(file, optionsForFile, redirect, containingFile, name, mode, res, depth)
			return
		}
		for key, res := range fileMods {
			if key.Name == name && res != nil {
				visitModuleRes(file, optionsForFile, redirect, containingFile, name, key.Mode, res, depth)
				return
			}
		}
	}

	visitFile = func(file *ast.SourceFile, depth int) {
		if file == nil {
			return
		}
		if prev, ok := lowestDepth[file]; ok && depth >= prev {
			return
		}
		lowestDepth[file] = depth
		seenPaths[file.Path()] = true

		var redirect module.ResolvedProjectReference
		if r := raw.GetRedirectForResolution(file); r != nil {
			redirect = r
		}
		optionsForFile := module.GetCompilerOptionsWithRedirect(raw.Options(), redirect)
		containingFile := file.FileName()
		if src := raw.GetSourceOfProjectReferenceIfOutputIncluded(file); src != "" {
			containingFile = src
		}
		noResolve := optionsForFile != nil && optionsForFile.NoResolve.IsTrue()
		if !noResolve {
			for _, ref := range file.ReferencedFiles {
				visitFile(raw.GetSourceFileFromReference(file, ref), depth)
			}
			for _, ref := range file.TypeReferenceDirectives {
				mode := ref.ResolutionMode
				if mode == core.ResolutionModeNone {
					mode = raw.GetDefaultResolutionModeForFile(file)
				}
				visitTypeRes(optionsForFile, redirect, containingFile, ref.FileName, mode, raw.GetResolvedTypeReferenceDirectiveFromTypeReferenceDirective(ref, file), depth)
			}
		}
		// Triple-slash lib references run before module imports (and even under
		// `noResolve: true`), matching TypeScript's findSourceFileWorker order.
		if raw.Options() == nil || !raw.Options().NoLib.IsTrue() {
			for _, ref := range file.LibReferenceDirectives {
				if libFileName, ok := tsoptions.GetLibFileName(ref.FileName); ok {
					visitFile(libSourceFile(libFileName), depth)
				}
			}
		}
		if !noResolve {
			isJS := ast.IsSourceFileJS(file)
			if optionsForFile != nil && optionsForFile.ImportHelpers.IsTrue() &&
				(isJS || (!file.IsDeclarationFile && (optionsForFile.GetIsolatedModules() || ast.IsExternalModule(file)))) {
				visitImplicit(file, optionsForFile, redirect, containingFile, "tslib", depth)
			}
			if optionsForFile != nil && (isJS || file.ScriptKind == core.ScriptKindTSX) {
				if jsxImport := ast.GetJSXRuntimeImport(ast.GetJSXImplicitImportBase(optionsForFile, file), optionsForFile); jsxImport != "" {
					visitImplicit(file, optionsForFile, redirect, containingFile, jsxImport, depth)
				}
			}
			for _, imp := range file.Imports() {
				if !ast.IsInJSFile(imp) && imp.Flags&ast.NodeFlagsJSDoc != 0 {
					continue
				}
				mode := raw.GetModeForUsageLocation(file, imp)
				visitModuleRes(file, optionsForFile, redirect, containingFile, imp.Text(), mode, raw.GetResolvedModuleFromModuleSpecifier(file, imp), depth)
			}
		}
		for _, sup := range file.SupplementalSourceFiles() {
			visitFile(sup, depth)
		}
	}

	rootNames := raw.CommandLine().FileNames()
	for _, rootName := range rootNames {
		visitFile(raw.GetSourceFile(rootName), 0)
	}

	// Match TypeScript's createProgram order: root files -> automatic type
	// directives (`compilerOptions.types` / `@types/*`, even under `noResolve`)
	// -> program-level `compilerOptions.lib` / default lib files.
	if len(rootNames) > 0 {
		autoPath := toPath(autoContainingFile)
		if autoRes := typeResolutions[autoPath]; len(autoRes) > 0 && raw.Options() != nil {
			var autoNames []string
			if raw.Options().UsesWildcardTypes() {
				if b.cache != nil {
					initWildcardTypeNames(raw, b.cache)
					autoNames = b.cache.wildcardTypeNames
				} else {
					autoNames = wildcardAutoTypeDirectiveNames(raw)
				}
			} else {
				autoNames = raw.Options().Types
			}
			for _, name := range autoNames {
				visitTypeRes(raw.Options(), nil, autoContainingFile, name, core.ResolutionModeNone, autoRes[module.ModeAwareCacheKey{Name: name, Mode: core.ResolutionModeNone}], 0)
			}
		}
		if raw.Options() == nil || !raw.Options().NoLib.IsTrue() {
			opts := raw.Options()
			if opts == nil || opts.Lib == nil {
				visitFile(libSourceFile(tsoptions.GetDefaultLibFileName(opts)), 0)
			} else {
				for _, lib := range opts.Lib {
					if libFileName, ok := tsoptions.GetLibFileName(lib); ok {
						visitFile(libSourceFile(libFileName), 0)
					}
				}
			}
		}
	}

	return entries
}
